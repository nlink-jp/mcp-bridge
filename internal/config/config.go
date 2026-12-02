// Package config loads and validates mcp-bridge's single configuration file.
//
// There is exactly one file and one shape. mcp-bridge's predecessor split
// configuration across a system-global file and per-server profiles, decoded
// one strictly and the other loosely, and read some keys only at login time
// and others only at run time. Nothing here is allowed to grow a second tier:
// a reader of config.json can see every setting that applies.
package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// File is the whole configuration file.
type File struct {
	Servers map[string]*Server `json:"servers"`
}

// Server describes one upstream MCP server.
//
// Authentication is selected by which field is present, not by a mode string:
// no auth field at all means no authentication, Headers means static headers,
// TokenCommand means an external command supplies a Bearer token, and OAuth
// means the authorization_code flow. An OAuth block that is present but empty
// (`"oauth": {}`) asks for endpoint and client discovery.
//
// TLSCertSHA256 pins the one certificate the server may present, in place of
// the usual verification. It exists for devices on a local network whose
// certificates cannot pass that verification (ADR-0005).
type Server struct {
	URL           string            `json:"url"`
	Headers       map[string]string `json:"headers,omitempty"`
	OAuth         *OAuth            `json:"oauth,omitempty"`
	TokenCommand  *TokenCommand     `json:"tokenCommand,omitempty"`
	TLSCertSHA256 string            `json:"tlsCertSha256,omitempty"`
}

// ParseCertSHA256 decodes a certificate fingerprint written as hex, with or
// without colons, in either case: the form openssl prints.
func ParseCertSHA256(value string) ([]byte, error) {
	sum, err := hex.DecodeString(strings.ReplaceAll(value, ":", ""))
	if err != nil || len(sum) != sha256.Size {
		return nil, fmt.Errorf("must be a SHA-256 fingerprint (64 hex digits, colons optional), got %q", value)
	}
	return sum, nil
}

// PinnedCertSHA256 returns the pinned digest, or nil when the server uses the
// usual verification. Validate guarantees a configured value parses, and an
// unusable one here would fall back to the stricter behaviour.
func (s *Server) PinnedCertSHA256() []byte {
	if s.TLSCertSHA256 == "" {
		return nil
	}
	sum, err := ParseCertSHA256(s.TLSCertSHA256)
	if err != nil {
		return nil
	}
	return sum
}

// OAuth holds the authorization_code settings for a pre-registered client.
//
// Providers that implement RFC 7591 Dynamic Client Registration need none of
// these: leave the block empty and mcp-bridge discovers the endpoints and
// registers a client. The fields exist for the providers that do not — Slack,
// GitHub Apps, Microsoft Entra ID — where an OAuth app is registered by hand
// and its redirect URI and token-endpoint authentication are fixed at
// registration time.
//
// A block with a ClientID and neither URL sits between the two: the client is
// the registered one, and the endpoints and scopes come from what the server
// publishes (ADR-0006).
//
// A block with a ClientMetadataURL names a Client ID Metadata Document: the
// document's URL is the client_id, the client is public, and the endpoints are
// always discovered (ADR-0010).
type OAuth struct {
	AuthorizeURL      string            `json:"authorizeUrl,omitempty"`
	TokenURL          string            `json:"tokenUrl,omitempty"`
	ClientID          string            `json:"clientId,omitempty"`
	ClientMetadataURL string            `json:"clientMetadataUrl,omitempty"`
	ClientSecret      string            `json:"clientSecret,omitempty"`
	Scopes            []string          `json:"scopes,omitempty"`
	ExtraParams       map[string]string `json:"extraParams,omitempty"`
	CallbackPort      int               `json:"callbackPort,omitempty"`
	CallbackScheme    string            `json:"callbackScheme,omitempty"`
	CallbackHost      string            `json:"callbackHost,omitempty"`
	ClientAuthMethod  string            `json:"clientAuthMethod,omitempty"`
}

// TokenCommand runs an external command whose stdout is a Bearer token.
type TokenCommand struct {
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
}

// AuthMode names how a server authenticates.
type AuthMode string

const (
	AuthNone            AuthMode = "none"
	AuthStaticHeaders   AuthMode = "static-headers"
	AuthTokenCommand    AuthMode = "token-command"
	AuthOAuthConfigured AuthMode = "oauth"
	AuthOAuthDiscover   AuthMode = "oauth-discover"
)

// AuthMode reports how this server authenticates. Validate guarantees the
// combinations are unambiguous before this is called.
func (s *Server) AuthMode() AuthMode {
	switch {
	case s.OAuth != nil && s.OAuth.isEmpty():
		return AuthOAuthDiscover
	case s.OAuth != nil:
		return AuthOAuthConfigured
	case s.TokenCommand != nil:
		return AuthTokenCommand
	case len(s.Headers) > 0:
		return AuthStaticHeaders
	default:
		return AuthNone
	}
}

// isEmpty reports whether the block carries no configuration at all, which is
// the request for discovery.
func (o *OAuth) isEmpty() bool {
	return o.AuthorizeURL == "" && o.TokenURL == "" && o.ClientID == "" &&
		o.ClientMetadataURL == "" && o.ClientSecret == "" && len(o.Scopes) == 0 && len(o.ExtraParams) == 0 &&
		o.CallbackPort == 0 && o.CallbackScheme == "" && o.CallbackHost == "" &&
		o.ClientAuthMethod == ""
}

// DiscoversEndpoints reports whether the block leaves the authorization and
// token endpoints to discovery. Validate guarantees they are written together
// or not at all.
func (o *OAuth) DiscoversEndpoints() bool {
	return o.AuthorizeURL == "" && o.TokenURL == ""
}

// CallbackSchemeOrDefault returns the loopback scheme to use for the OAuth
// callback listener.
func (o *OAuth) CallbackSchemeOrDefault() string {
	if o.CallbackScheme == "" {
		return "http"
	}
	return o.CallbackScheme
}

// CallbackHostOrDefault returns the host name the redirect URI carries.
//
// Left unset it follows the scheme, as it did before the key existed: the IP
// literal for http, and the name for https, where providers that restrict
// redirect URIs to host names reject the literal. It is a key of its own
// because a provider's rule is about the name and not the scheme: Microsoft
// Entra ID accepts an http redirect URI only for localhost (ADR-0006).
func (o *OAuth) CallbackHostOrDefault() string {
	if o.CallbackHost != "" {
		return o.CallbackHost
	}
	if o.CallbackSchemeOrDefault() == "https" {
		return "localhost"
	}
	return "127.0.0.1"
}

// ClientAuthMethodOrDefault returns how client credentials reach the token
// endpoint (RFC 6749 §2.3.1).
func (o *OAuth) ClientAuthMethodOrDefault() string {
	if o.ClientAuthMethod == "" {
		return "post"
	}
	return o.ClientAuthMethod
}

// Load reads and validates the configuration file at path.
//
// Decoding is strict: an unknown key is an error, not a shrug. Configuration
// is hand-written, and a silently ignored "callbackSchema" (for the correct
// "callbackScheme") turns into a feature that simply never happens, with
// nothing on screen to explain why.
func Load(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f File
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := f.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &f, nil
}

// Server returns the named server, or an error naming what is configured.
// The error lists the alternatives because the common failure is a typo in a
// name the MCP client passes, where the fix is obvious once the list is shown.
func (f *File) Server(name string) (*Server, error) {
	if s, ok := f.Servers[name]; ok {
		return s, nil
	}
	known := f.Names()
	if len(known) == 0 {
		return nil, fmt.Errorf("no server %q: the config defines no servers", name)
	}
	return nil, fmt.Errorf("no server %q: configured servers are %s", name, strings.Join(known, ", "))
}

// Names returns the configured server names in sorted order.
func (f *File) Names() []string {
	names := make([]string, 0, len(f.Servers))
	for name := range f.Servers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Validate checks every server. All problems are reported together: fixing a
// config file one error per run is needless work when the file is right there.
func (f *File) Validate() error {
	if len(f.Servers) == 0 {
		return fmt.Errorf("no servers configured")
	}
	var problems []string
	for _, name := range f.Names() {
		if err := validateName(name); err != nil {
			problems = append(problems, err.Error())
			continue
		}
		srv := f.Servers[name]
		if srv == nil {
			problems = append(problems, fmt.Sprintf("server %q: empty definition", name))
			continue
		}
		for _, err := range srv.problems(name) {
			problems = append(problems, err.Error())
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("invalid config:\n  - %s", strings.Join(problems, "\n  - "))
	}
	return nil
}

// validateName rejects names that cannot safely become a directory. Server
// names are used as the last path element of the state directory, so a name
// containing a separator or "." would place token files outside it.
func validateName(name string) error {
	switch {
	case name == "":
		return fmt.Errorf("server name must not be empty")
	case name == "." || name == "..":
		return fmt.Errorf("server name %q is not a usable directory name", name)
	case strings.ContainsRune(name, '/'), strings.ContainsRune(name, filepath.Separator):
		return fmt.Errorf("server name %q must not contain a path separator", name)
	case strings.ContainsRune(name, 0):
		return fmt.Errorf("server name contains a null byte")
	}
	return nil
}

// problems returns every validation failure for one server.
func (s *Server) problems(name string) []error {
	var errs []error
	add := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf("server %q: "+format, append([]any{name}, args...)...))
	}

	switch {
	case s.URL == "":
		add("url is required")
	default:
		u, err := url.Parse(s.URL)
		switch {
		case err != nil:
			add("url %q is not a valid URL: %v", s.URL, err)
		case u.Scheme != "http" && u.Scheme != "https":
			add("url must be http or https, got %q", u.Scheme)
		case u.Host == "":
			add("url %q has no host", s.URL)
		}
	}

	if s.OAuth != nil && s.TokenCommand != nil {
		add("oauth and tokenCommand are mutually exclusive")
	}
	if s.TokenCommand != nil && s.TokenCommand.Command == "" {
		add("tokenCommand.command is required")
	}
	for header := range s.Headers {
		if header == "" {
			add("headers contains an empty header name")
			continue
		}
		if isProtocolHeader(header) {
			add("headers cannot set %q: mcp-bridge derives the MCP protocol headers from each message (ADR-0008 §4)", header)
		}
	}

	if s.TLSCertSHA256 != "" {
		if _, err := ParseCertSHA256(s.TLSCertSHA256); err != nil {
			add("tlsCertSha256 %v", err)
		}
		if u, err := url.Parse(s.URL); err == nil && u.Scheme == "http" {
			add("tlsCertSha256 requires an https url: an http connection has no certificate to compare")
		}
		if s.OAuth != nil {
			add("tlsCertSha256 cannot be combined with oauth: the login talks to endpoints the pin does not cover")
		}
	}

	if s.OAuth != nil && !s.OAuth.isEmpty() {
		errs = append(errs, s.OAuth.problems(name)...)
	}
	return errs
}

// problems validates a populated OAuth block. An empty block means discovery
// and never reaches here.
func (o *OAuth) problems(name string) []error {
	var errs []error
	add := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf("server %q: "+format, append([]any{name}, args...)...))
	}

	if o.ClientMetadataURL != "" {
		o.metadataDocumentProblems(add)
	} else {
		o.preRegisteredProblems(add)
	}

	if o.CallbackPort != 0 && (o.CallbackPort < 1 || o.CallbackPort > 65535) {
		add("oauth.callbackPort must be between 1 and 65535, got %d", o.CallbackPort)
	}

	switch o.CallbackScheme {
	case "", "http", "https":
	default:
		add("oauth.callbackScheme must be \"http\" or \"https\", got %q", o.CallbackScheme)
	}

	switch o.CallbackHost {
	case "", "127.0.0.1", "localhost":
	default:
		add("oauth.callbackHost must be \"127.0.0.1\" or \"localhost\", got %q", o.CallbackHost)
	}

	switch o.ClientAuthMethod {
	case "", "post", "basic", "none":
		if o.ClientMetadataURL != "" {
			if o.ClientAuthMethod != "" && o.ClientAuthMethod != "none" {
				add("oauth.clientAuthMethod must be \"none\" or absent with oauth.clientMetadataUrl, got %q: "+
					"a client metadata document client has no secret to present", o.ClientAuthMethod)
			}
			break
		}
		if o.ClientAuthMethod == "basic" && o.ClientSecret == "" {
			add("oauth.clientAuthMethod \"basic\" requires oauth.clientSecret")
		}
		if o.ClientAuthMethod == "none" && o.ClientSecret != "" {
			add("oauth.clientAuthMethod \"none\" forbids oauth.clientSecret (use \"post\" or \"basic\" for a confidential client)")
		}
	default:
		add("oauth.clientAuthMethod must be \"post\", \"basic\", or \"none\", got %q", o.ClientAuthMethod)
	}

	return errs
}

// preRegisteredProblems checks the client and the endpoints of a block that
// names its client by clientId.
func (o *OAuth) preRegisteredProblems(add func(string, ...any)) {
	// A block with anything in it describes a pre-registered client, and that
	// needs the client's ID. The endpoints are another matter: write both, or
	// leave both out and they are taken from what the server publishes
	// (ADR-0006). One without the other is the dangerous case — enough to look
	// configured, not enough to say which was meant.
	if o.ClientID == "" {
		add("oauth.clientId is required for a pre-registered OAuth client " +
			"(or oauth.clientMetadataUrl for a Client ID Metadata Document; " +
			"use \"oauth\": {} to discover the endpoints and register a client instead)")
	}
	switch {
	case o.AuthorizeURL == "" && o.TokenURL != "":
		add("oauth.authorizeUrl is missing: write it beside oauth.tokenUrl, or leave both out to discover them")
	case o.AuthorizeURL != "" && o.TokenURL == "":
		add("oauth.tokenUrl is missing: write it beside oauth.authorizeUrl, or leave both out to discover them")
	}
	// A discovered token endpoint is wherever the server's response points. A
	// secret is sent only to an endpoint this file names.
	if o.DiscoversEndpoints() && o.ClientSecret != "" {
		add("oauth.clientSecret needs oauth.authorizeUrl and oauth.tokenUrl: " +
			"a secret is sent only to a token endpoint written in this file, not to a discovered one")
	}

	for _, field := range []struct {
		name, value string
	}{
		{"oauth.authorizeUrl", o.AuthorizeURL},
		{"oauth.tokenUrl", o.TokenURL},
	} {
		if field.value == "" {
			continue
		}
		u, err := url.Parse(field.value)
		if err != nil || u.Scheme != "https" {
			add("%s must be an https URL, got %q", field.name, field.value)
		}
	}
}

// metadataDocumentProblems checks a block that names its client by a Client
// ID Metadata Document (ADR-0010). The rules for a clientId block do not apply
// to it, so that one mistake reports one error.
func (o *OAuth) metadataDocumentProblems(add func(string, ...any)) {
	if err := CheckClientMetadataURL(o.ClientMetadataURL); err != nil {
		add("oauth.clientMetadataUrl %v", err)
	}
	if o.ClientID != "" {
		add("oauth.clientId and oauth.clientMetadataUrl cannot both be set: it would be unclear which is sent as the client_id")
	}
	if o.ClientSecret != "" {
		add("oauth.clientSecret cannot be used with oauth.clientMetadataUrl: a client metadata document client has no secret")
	}
	if o.AuthorizeURL != "" || o.TokenURL != "" {
		add("oauth.authorizeUrl and oauth.tokenUrl cannot be used with oauth.clientMetadataUrl: " +
			"its endpoints are always discovered, which is where support for the document is checked")
	}
	if _, ok := o.ExtraParams["resource"]; ok {
		add("oauth.extraParams cannot set \"resource\" with oauth.clientMetadataUrl: mcp-bridge sends it")
	}
}

// CheckClientMetadataURL applies the conditions a Client ID Metadata Document
// URL must meet (draft-ietf-oauth-client-id-metadata-document §3): https, a
// host, a path other than "/", and no user information, fragment, or "." or
// ".." segment. A query is discouraged there, not forbidden, so it passes.
func CheckClientMetadataURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return fmt.Errorf("must be an https URL with a host, got %q", raw)
	}
	if u.User != nil {
		return fmt.Errorf("must not contain a user name or password, got %q", raw)
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return fmt.Errorf("must not contain a fragment, got %q", raw)
	}
	path := u.EscapedPath()
	if path == "" || path == "/" {
		return fmt.Errorf("must have a path other than \"/\", got %q", raw)
	}
	// Segments are compared as written: an encoded dot is still a dot to the
	// server that resolves the path.
	for _, segment := range strings.Split(path, "/") {
		switch strings.ToLower(segment) {
		case ".", "..", "%2e", "%2e%2e", ".%2e", "%2e.":
			return fmt.Errorf("must not contain a \".\" or \"..\" path segment, got %q", raw)
		}
	}
	return nil
}

// isProtocolHeader reports whether name is one of the MCP protocol headers
// the transport derives from each message body: MCP-Protocol-Version,
// Mcp-Method, Mcp-Name, or any Mcp-Param-*. Header names are
// case-insensitive.
func isProtocolHeader(name string) bool {
	n := strings.ToLower(name)
	switch n {
	case "mcp-protocol-version", "mcp-method", "mcp-name":
		return true
	}
	return strings.HasPrefix(n, "mcp-param-")
}
