package cli

import (
	"fmt"
	"io"

	"github.com/nlink-jp/mcp-bridge/internal/config"
	"github.com/nlink-jp/mcp-bridge/internal/oauth"
	"github.com/nlink-jp/mcp-bridge/internal/tokencmd"
	"github.com/nlink-jp/mcp-bridge/internal/transport"
)

// transportOptions turns a server's authentication settings into the options
// the transport needs to authenticate every request.
//
// A missing OAuth login is an error here. run uses this: an MCP client that
// launches the bridge cannot surface a per-request failure as legibly as a
// terminal can, so refusing to start with the login command named is kinder
// than a session where every call fails.
func transportOptions(srv *config.Server, name string, logs io.Writer) ([]transport.Option, error) {
	opts, _, err := buildTransportOptions(srv, name, logs, false)
	return opts, err
}

// credential describes what the connection will present, for reporting.
type credential struct {
	mode config.AuthMode
	// presented is false when nothing will be sent: either none is configured,
	// or an OAuth login is missing and the caller allowed that.
	presented bool
	// why explains a false presented, in words meant for a user.
	why string
}

// buildTransportOptions assembles the transport options and reports what will
// be presented.
//
// When allowMissingLogin is set, a server with no stored login yields a
// transport that sends no credential rather than an error. inspect uses this:
// its whole job is answering "is this configuration right?", and before the
// first login is exactly when that gets asked. Many MCP servers answer
// initialize and tools/list unauthenticated — the Google Workspace servers do —
// so there is real information to be had without a token.
func buildTransportOptions(srv *config.Server, name string, logs io.Writer, allowMissingLogin bool) ([]transport.Option, credential, error) {
	opts, cred, err := authOptions(srv, name, logs, allowMissingLogin)
	opts = append(opts, connectionOptions(srv)...)
	// The transport's log quotes upstream text (a body that is not JSON, a
	// removed tool's name). Every caller gets it through printable(), so no
	// command can forget to filter it — inspect's Logs is not filtered
	// elsewhere, and a second filter on Run's is harmless.
	return append(opts, transport.WithLogs(printable(logs))), cred, err
}

// connectionOptions holds what every connection to the server needs whether or
// not it carries a credential, so that inspect's unauthenticated probe reaches
// the server the same way the session does.
func connectionOptions(srv *config.Server) []transport.Option {
	if sum := srv.PinnedCertSHA256(); sum != nil {
		return []transport.Option{transport.WithPinnedCert(sum)}
	}
	return nil
}

// authOptions turns the server's authentication settings into transport
// options.
func authOptions(srv *config.Server, name string, logs io.Writer, allowMissingLogin bool) ([]transport.Option, credential, error) {
	mode := srv.AuthMode()
	switch mode {
	case config.AuthNone:
		return nil, credential{mode: mode, why: "no credential is configured"}, nil

	case config.AuthStaticHeaders:
		return []transport.Option{transport.WithHeaders(srv.Headers)},
			credential{mode: mode, presented: true}, nil

	case config.AuthTokenCommand:
		provider := tokencmd.New(srv.TokenCommand.Command, srv.TokenCommand.Args, 0)
		return []transport.Option{
				transport.WithTokenProvider(provider),
				transport.WithHeaders(srv.Headers),
			},
			credential{mode: mode, presented: true}, nil

	case config.AuthOAuthConfigured, config.AuthOAuthDiscover:
		provider, err := oauthProvider(srv, name, logs)
		if err != nil {
			if !allowMissingLogin {
				return nil, credential{mode: mode}, err
			}
			var opts []transport.Option
			if len(srv.Headers) > 0 {
				opts = append(opts, transport.WithHeaders(srv.Headers))
			}
			return opts, credential{mode: mode, why: "not logged in"}, nil
		}
		return []transport.Option{
				transport.WithTokenProvider(provider),
				transport.WithHeaders(srv.Headers),
			},
			credential{mode: mode, presented: true}, nil

	default:
		return nil, credential{mode: mode}, fmt.Errorf("server %q: unknown authentication mode", name)
	}
}

// oauthProvider builds a token provider over the stored login.
//
// A server whose oauth block leaves the endpoints out — empty, or with only a
// pre-registered client — has none in the config file; they were recorded by
// the login, so they come from the stored discovery result. Losing that is
// recoverable — log in again — and the error says so rather than reporting a
// missing file.
func oauthProvider(srv *config.Server, name string, logs io.Writer) (*oauth.Provider, error) {
	tokensPath, err := config.TokensPath(name)
	if err != nil {
		return nil, err
	}

	cfg := oauth.ProviderConfig{
		ServerName: name,
		TokensPath: tokensPath,
		Logs:       logs,
	}
	if o := srv.OAuth; o != nil && o.ClientMetadataURL != "" {
		return metadataDocumentProvider(srv, name, o.ClientMetadataURL, cfg)
	}
	if o := srv.OAuth; o != nil {
		cfg.TokenURL = o.TokenURL
		cfg.ClientID = o.ClientID
		cfg.ClientSecret = o.ClientSecret
		cfg.ClientAuthMethod = o.ClientAuthMethod
	}

	if cfg.TokenURL == "" || cfg.ClientID == "" {
		discoveryPath, err := config.DiscoveryPath(name)
		if err != nil {
			return nil, err
		}
		discovered, ok := oauth.LoadDiscovered(discoveryPath)
		if !ok {
			return nil, fmt.Errorf("server %q has no OAuth endpoints configured and nothing was discovered yet: run \"mcp-bridge login %s\"", name, name)
		}
		// Only a client metadata document login records a resource. Its
		// tokens belong to the document's client and are renewed with the
		// resource, which this configuration no longer names.
		if discovered.Resource != "" {
			return nil, fmt.Errorf("the login stored for %q was made with a client metadata document, which the configuration no longer names: run \"mcp-bridge login %s\"",
				name, name)
		}
		if cfg.TokenURL == "" {
			// The stored endpoint was discovered, and is held to the condition
			// discovery applies: an earlier version stored whatever it was
			// handed, and the refresh request carries the refresh token and
			// the client's secret.
			if discovered.TokenURL != "" {
				if err := oauth.CheckDiscoveredURL(discovered.TokenURL, srv.URL); err != nil {
					return nil, fmt.Errorf("the token endpoint stored for %q cannot be used: %w (run \"mcp-bridge login %s\" to discover it again)",
						name, err, name)
				}
			}
			cfg.TokenURL = discovered.TokenURL
		}
		// A stored secret belongs to the client it was issued with. When the
		// configuration names its own client, a secret left by an earlier
		// dynamic registration is not that client's and must not go out
		// beside its ID.
		if cfg.ClientID == "" {
			cfg.ClientID = discovered.ClientID
			if cfg.ClientSecret == "" {
				cfg.ClientSecret = discovered.ClientSecret
			}
		}
		// A dynamically registered client is public, so it has no secret to
		// present at the token endpoint.
		if cfg.ClientAuthMethod == "" && cfg.ClientSecret == "" {
			cfg.ClientAuthMethod = "none"
		}
	}

	return oauth.NewProvider(cfg)
}

// metadataDocumentProvider supplies tokens for a client named by a Client ID
// Metadata Document (ADR-0010). Its endpoints are always discovered, so they
// and the resource its renewals send come from what the login stored. A
// stored result for another client, or one without a resource, belongs to a
// login made before the configuration named this document.
func metadataDocumentProvider(srv *config.Server, name, documentURL string, cfg oauth.ProviderConfig) (*oauth.Provider, error) {
	discoveryPath, err := config.DiscoveryPath(name)
	if err != nil {
		return nil, err
	}
	discovered, ok := oauth.LoadDiscovered(discoveryPath)
	if !ok {
		return nil, fmt.Errorf("server %q has no OAuth endpoints configured and nothing was discovered yet: run \"mcp-bridge login %s\"", name, name)
	}
	if discovered.ClientID != documentURL {
		return nil, fmt.Errorf("the login stored for %q was made for another client than the client metadata document %s: run \"mcp-bridge login %s\"",
			name, documentURL, name)
	}
	if discovered.Resource == "" {
		return nil, fmt.Errorf("the login stored for %q records no resource, which a client metadata document login sends with every renewal: run \"mcp-bridge login %s\"",
			name, name)
	}
	if discovered.TokenURL != "" {
		if err := oauth.CheckDiscoveredURL(discovered.TokenURL, srv.URL); err != nil {
			return nil, fmt.Errorf("the token endpoint stored for %q cannot be used: %w (run \"mcp-bridge login %s\" to discover it again)",
				name, err, name)
		}
	}
	cfg.TokenURL = discovered.TokenURL
	cfg.ClientID = documentURL
	cfg.ClientAuthMethod = "none"
	cfg.Resource = discovered.Resource
	return oauth.NewProvider(cfg)
}

// oauthSettings maps the config block onto the login flow's own settings.
func oauthSettings(srv *config.Server) oauth.Settings {
	o := srv.OAuth
	if o == nil {
		return oauth.Settings{}
	}
	return oauth.Settings{
		AuthorizeURL:     o.AuthorizeURL,
		TokenURL:         o.TokenURL,
		ClientID:         o.ClientID,
		ClientSecret:     o.ClientSecret,
		Scopes:           o.Scopes,
		ExtraParams:      o.ExtraParams,
		CallbackPort:     o.CallbackPort,
		CallbackScheme:   o.CallbackScheme,
		CallbackHost:     o.CallbackHost,
		ClientAuthMethod: o.ClientAuthMethod,

		ClientMetadataURL: o.ClientMetadataURL,
	}
}
