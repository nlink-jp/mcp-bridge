package config

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// write puts content in a temp file and returns its path.
func write(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func mustLoad(t *testing.T, content string) *File {
	t.Helper()
	f, err := Load(write(t, content))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return f
}

func loadErr(t *testing.T, content string) string {
	t.Helper()
	_, err := Load(write(t, content))
	if err == nil {
		t.Fatal("expected an error, got none")
	}
	return err.Error()
}

const pinHex = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"

// openssl prints colons and capitals; a value pasted from anywhere else may
// have neither. They all name the same certificate.
func TestPinAcceptsTheFormsAFingerprintComesIn(t *testing.T) {
	colons := "00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF"
	for _, value := range []string{colons, strings.ToLower(colons), pinHex, strings.ToUpper(pinHex)} {
		f := mustLoad(t, `{"servers":{"s":{"url":"https://e.example.com/mcp","tlsCertSha256":"`+value+`"}}}`)
		srv, _ := f.Server("s")
		if got := hex.EncodeToString(srv.PinnedCertSHA256()); got != pinHex {
			t.Errorf("%q decoded to %s", value, got)
		}
	}
}

func TestNoPinMeansUsualVerification(t *testing.T) {
	f := mustLoad(t, `{"servers":{"s":{"url":"https://e.example.com/mcp"}}}`)
	srv, _ := f.Server("s")
	if got := srv.PinnedCertSHA256(); got != nil {
		t.Errorf("PinnedCertSHA256 = %x, want nil", got)
	}
}

func TestPinValidation(t *testing.T) {
	cases := []struct {
		name, server, want string
	}{
		{"too short", `"url":"https://e.example.com/mcp","tlsCertSha256":"95:1F"`, "must be a SHA-256 fingerprint"},
		{"not hex", `"url":"https://e.example.com/mcp","tlsCertSha256":"` + strings.Repeat("z", 64) + `"`, "must be a SHA-256 fingerprint"},
		{"algorithm prefix", `"url":"https://e.example.com/mcp","tlsCertSha256":"sha256:` + pinHex + `"`, "must be a SHA-256 fingerprint"},
		{"http url", `"url":"http://e.example.com/mcp","tlsCertSha256":"` + pinHex + `"`, "requires an https url"},
		{"with discovery oauth", `"url":"https://e.example.com/mcp","oauth":{},"tlsCertSha256":"` + pinHex + `"`, "cannot be combined with oauth"},
		{
			"with configured oauth",
			`"url":"https://e.example.com/mcp","oauth":{"authorizeUrl":"https://a.example.com/a","tokenUrl":"https://a.example.com/t","clientId":"id"},"tlsCertSha256":"` + pinHex + `"`,
			"cannot be combined with oauth",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if msg := loadErr(t, `{"servers":{"s":{`+tc.server+`}}}`); !strings.Contains(msg, tc.want) {
				t.Errorf("error %q does not contain %q", msg, tc.want)
			}
		})
	}
}

func TestLoadMinimal(t *testing.T) {
	f := mustLoad(t, `{"servers":{"plain":{"url":"https://mcp.example.com/mcp"}}}`)
	srv, err := f.Server("plain")
	if err != nil {
		t.Fatal(err)
	}
	if srv.URL != "https://mcp.example.com/mcp" {
		t.Errorf("url = %q", srv.URL)
	}
	if got := srv.AuthMode(); got != AuthNone {
		t.Errorf("AuthMode = %q, want %q", got, AuthNone)
	}
}

// The predecessor decoded one config file strictly and another loosely, so a
// typo was fatal in one file and invisible in the other. Here there is one
// file and it is strict.
func TestUnknownKeyIsRejected(t *testing.T) {
	// "callbackSchema" for "callbackScheme" is the exact typo that silently
	// disabled https callbacks in the predecessor.
	msg := loadErr(t, `{"servers":{"s":{"url":"https://e.example.com/mcp",
		"oauth":{"authorizeUrl":"https://a.example.com/authorize",
		"tokenUrl":"https://a.example.com/token","clientId":"id",
		"callbackSchema":"https"}}}}`)
	if !strings.Contains(msg, "callbackSchema") {
		t.Errorf("error does not name the offending key: %s", msg)
	}
}

func TestUnknownTopLevelKeyIsRejected(t *testing.T) {
	msg := loadErr(t, `{"telemetry":{"otlp":{}},"servers":{"s":{"url":"https://e.example.com/mcp"}}}`)
	if !strings.Contains(msg, "telemetry") {
		t.Errorf("error does not name the offending key: %s", msg)
	}
}

func TestAuthModeSelection(t *testing.T) {
	cases := []struct {
		name, server string
		want         AuthMode
	}{
		{"none", `{"url":"https://e.example.com/mcp"}`, AuthNone},
		{"headers", `{"url":"https://e.example.com/mcp","headers":{"Authorization":"Bearer x"}}`, AuthStaticHeaders},
		{"tokenCommand", `{"url":"https://e.example.com/mcp","tokenCommand":{"command":"gcloud"}}`, AuthTokenCommand},
		{"discover", `{"url":"https://e.example.com/mcp","oauth":{}}`, AuthOAuthDiscover},
		{"configured", `{"url":"https://e.example.com/mcp","oauth":{"authorizeUrl":"https://a.example.com/a","tokenUrl":"https://a.example.com/t","clientId":"id"}}`, AuthOAuthConfigured},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := mustLoad(t, `{"servers":{"s":`+tc.server+`}}`)
			if got := f.Servers["s"].AuthMode(); got != tc.want {
				t.Errorf("AuthMode = %q, want %q", got, tc.want)
			}
		})
	}
}

// An absent oauth key and an empty one mean different things, and JSON's null
// vs {} distinction is the only thing carrying that. Pin it.
func TestEmptyOAuthDiffersFromAbsent(t *testing.T) {
	absent := mustLoad(t, `{"servers":{"s":{"url":"https://e.example.com/mcp"}}}`)
	if absent.Servers["s"].OAuth != nil {
		t.Error("absent oauth decoded to a non-nil block")
	}
	empty := mustLoad(t, `{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{}}}}`)
	if empty.Servers["s"].OAuth == nil {
		t.Fatal("empty oauth decoded to nil — discovery would never be requested")
	}
}

func TestValidationErrors(t *testing.T) {
	cases := []struct {
		name, config, want string
	}{
		{"no servers", `{"servers":{}}`, "no servers configured"},
		{"missing url", `{"servers":{"s":{}}}`, "url is required"},
		{"bad scheme", `{"servers":{"s":{"url":"ftp://e.example.com"}}}`, "url must be http or https"},
		{"no host", `{"servers":{"s":{"url":"https:///mcp"}}}`, "has no host"},
		{
			"oauth and tokenCommand",
			`{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{},"tokenCommand":{"command":"x"}}}}`,
			"mutually exclusive",
		},
		{
			"tokenCommand without command",
			`{"servers":{"s":{"url":"https://e.example.com/mcp","tokenCommand":{"args":["x"]}}}}`,
			"tokenCommand.command is required",
		},
		{
			"a block with settings and no client",
			`{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{"scopes":["a"],"callbackPort":8080}}}}`,
			"oauth.clientId is required",
		},
		{
			"endpoints without a client",
			`{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{"authorizeUrl":"https://a.example.com/a","tokenUrl":"https://a.example.com/t"}}}}`,
			"oauth.clientId is required",
		},
		{
			"token endpoint without the authorize one",
			`{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{"clientId":"id","tokenUrl":"https://a.example.com/t"}}}}`,
			"oauth.authorizeUrl is missing",
		},
		{
			"authorize endpoint without the token one",
			`{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{"clientId":"id","authorizeUrl":"https://a.example.com/a"}}}}`,
			"oauth.tokenUrl is missing",
		},
		{
			"a secret with discovered endpoints",
			`{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{"clientId":"id","clientSecret":"s"}}}}`,
			"oauth.clientSecret needs oauth.authorizeUrl and oauth.tokenUrl",
		},
		{
			"basic with discovered endpoints",
			`{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{"clientId":"id","clientAuthMethod":"basic"}}}}`,
			`"basic" requires oauth.clientSecret`,
		},
		{
			"callback port range",
			`{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{"authorizeUrl":"https://a.example.com/a","tokenUrl":"https://a.example.com/t","clientId":"id","callbackPort":70000}}}}`,
			"callbackPort must be between 1 and 65535",
		},
		{
			"callback scheme",
			`{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{"authorizeUrl":"https://a.example.com/a","tokenUrl":"https://a.example.com/t","clientId":"id","callbackScheme":"ftp"}}}}`,
			"callbackScheme must be",
		},
		{
			"callback host",
			`{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{"authorizeUrl":"https://a.example.com/a","tokenUrl":"https://a.example.com/t","clientId":"id","callbackHost":"::1"}}}}`,
			`callbackHost must be "127.0.0.1" or "localhost"`,
		},
		{
			"callback host alone is not an empty block",
			`{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{"callbackHost":"localhost"}}}}`,
			"oauth.clientId",
		},
		{
			"client auth method",
			`{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{"authorizeUrl":"https://a.example.com/a","tokenUrl":"https://a.example.com/t","clientId":"id","clientAuthMethod":"jwt"}}}}`,
			"clientAuthMethod must be",
		},
		{
			"basic without secret",
			`{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{"authorizeUrl":"https://a.example.com/a","tokenUrl":"https://a.example.com/t","clientId":"id","clientAuthMethod":"basic"}}}}`,
			`"basic" requires oauth.clientSecret`,
		},
		{
			"none with secret",
			`{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{"authorizeUrl":"https://a.example.com/a","tokenUrl":"https://a.example.com/t","clientId":"id","clientSecret":"s","clientAuthMethod":"none"}}}}`,
			`"none" forbids oauth.clientSecret`,
		},
		{
			"http token endpoint",
			`{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{"authorizeUrl":"https://a.example.com/a","tokenUrl":"http://a.example.com/t","clientId":"id"}}}}`,
			"must be an https URL",
		},
		{
			"name with separator",
			`{"servers":{"a/b":{"url":"https://e.example.com/mcp"}}}`,
			"must not contain a path separator",
		},
		{"name is dotdot", `{"servers":{"..":{"url":"https://e.example.com/mcp"}}}`, "not a usable directory name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if msg := loadErr(t, tc.config); !strings.Contains(msg, tc.want) {
				t.Errorf("error %q does not contain %q", msg, tc.want)
			}
		})
	}
}

// Fixing a config one error per run is needless work when the file is open.
func TestAllProblemsReportedTogether(t *testing.T) {
	msg := loadErr(t, `{"servers":{"a":{},"b":{"url":"ftp://x.example.com"}}}`)
	if !strings.Contains(msg, "url is required") || !strings.Contains(msg, "must be http or https") {
		t.Errorf("only some problems reported: %s", msg)
	}
}

func TestServerLookupListsAlternatives(t *testing.T) {
	f := mustLoad(t, `{"servers":{"slack":{"url":"https://e.example.com/mcp"},"aws":{"url":"https://e.example.com/mcp"}}}`)
	_, err := f.Server("slak")
	if err == nil {
		t.Fatal("expected an error for an unknown server")
	}
	if !strings.Contains(err.Error(), "aws, slack") {
		t.Errorf("error does not list the configured servers: %v", err)
	}
}

func TestMissingFileError(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "absent.json"))
	if err == nil || !strings.Contains(err.Error(), "read config") {
		t.Errorf("unhelpful error for a missing file: %v", err)
	}
}

func TestDefaults(t *testing.T) {
	o := &OAuth{}
	if got := o.CallbackSchemeOrDefault(); got != "http" {
		t.Errorf("default callback scheme = %q", got)
	}
	if got := o.ClientAuthMethodOrDefault(); got != "post" {
		t.Errorf("default client auth method = %q", got)
	}
}

// An unset callback host follows the scheme, which is what both did before the
// key existed; a written one is taken as written, under either scheme.
func TestCallbackHostDefault(t *testing.T) {
	cases := []struct {
		scheme, host, want string
	}{
		{"", "", "127.0.0.1"},
		{"http", "", "127.0.0.1"},
		{"https", "", "localhost"},
		{"http", "localhost", "localhost"},
		{"https", "127.0.0.1", "127.0.0.1"},
	}
	for _, tc := range cases {
		o := &OAuth{CallbackScheme: tc.scheme, CallbackHost: tc.host}
		if got := o.CallbackHostOrDefault(); got != tc.want {
			t.Errorf("scheme %q host %q: got %q, want %q", tc.scheme, tc.host, got, tc.want)
		}
	}
}

// A pre-registered client may leave its endpoints to discovery: the shape a
// Microsoft Entra ID app takes, where the client is registered by hand and the
// rest is published by the server (ADR-0006).
func TestClientWithoutEndpointsIsAccepted(t *testing.T) {
	for name, block := range map[string]string{
		"the client alone":   `{"clientId":"id"}`,
		"as a public client": `{"clientId":"id","clientAuthMethod":"none","callbackHost":"localhost","callbackPort":8080}`,
		"with its scopes":    `{"clientId":"id","scopes":["api://x/.default","offline_access"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := mustLoad(t, `{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":`+block+`}}}`)
			srv := f.Servers["s"]
			if !srv.OAuth.DiscoversEndpoints() {
				t.Error("the block is not seen as discovering its endpoints")
			}
			// No new mode name: it is a configured client like any other.
			if got := srv.AuthMode(); got != AuthOAuthConfigured {
				t.Errorf("AuthMode = %q, want %q", got, AuthOAuthConfigured)
			}
		})
	}
}

func TestWrittenEndpointsAreNotDiscovered(t *testing.T) {
	f := mustLoad(t, `{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{"authorizeUrl":"https://a.example.com/a","tokenUrl":"https://a.example.com/t","clientId":"id","clientSecret":"s"}}}}`)
	if f.Servers["s"].OAuth.DiscoversEndpoints() {
		t.Error("a block with both endpoints is seen as discovering them")
	}
}

func TestCallbackHostIsAccepted(t *testing.T) {
	for _, host := range []string{"localhost", "127.0.0.1"} {
		f := mustLoad(t, `{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{"authorizeUrl":"https://a.example.com/a","tokenUrl":"https://a.example.com/t","clientId":"id","callbackHost":"`+host+`"}}}}`)
		if got := f.Servers["s"].OAuth.CallbackHost; got != host {
			t.Errorf("callbackHost = %q, want %q", got, host)
		}
	}
}

// The transport derives the MCP protocol headers from each message; a static
// header of the same name would contradict the body (ADR-0008 §4).
func TestProtocolHeadersCannotBeConfigured(t *testing.T) {
	for _, name := range []string{
		"MCP-Protocol-Version", "mcp-protocol-version", "Mcp-Method", "MCP-METHOD",
		"Mcp-Name", "Mcp-Param-Owner", "mcp-param-x",
	} {
		msg := loadErr(t, `{"servers":{"s":{"url":"https://e.example.com/mcp","headers":{"`+name+`":"v"}}}}`)
		if !strings.Contains(msg, "cannot set") || !strings.Contains(msg, name) {
			t.Errorf("%s: error %q does not refuse the protocol header", name, msg)
		}
	}
	// Names that only resemble one are ordinary headers.
	for _, name := range []string{"X-Mcp-Method", "Mcp-Session", "Mcp-Parameter"} {
		path := write(t, `{"servers":{"s":{"url":"https://e.example.com/mcp","headers":{"`+name+`":"v"}}}}`)
		if _, err := Load(path); err != nil {
			t.Errorf("%s was refused: %v", name, err)
		}
	}
}

const cimdURL = "https://example.org/mcp-bridge/client-metadata.json"

// A block naming a Client ID Metadata Document is a configured client whose
// endpoints are discovered (ADR-0010).
func TestClientMetadataURLIsAccepted(t *testing.T) {
	for _, block := range []string{
		`{"clientMetadataUrl":"` + cimdURL + `"}`,
		`{"clientMetadataUrl":"` + cimdURL + `","clientAuthMethod":"none","scopes":["a","offline_access"],"callbackHost":"localhost","callbackPort":53121,"extraParams":{"prompt":"consent"}}`,
		// A query is discouraged by the draft, not forbidden.
		`{"clientMetadataUrl":"https://example.org/doc?v=1"}`,
	} {
		f := mustLoad(t, `{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":`+block+`}}}`)
		o := f.Servers["s"].OAuth
		if !o.DiscoversEndpoints() {
			t.Errorf("%s: the block is not seen as discovering its endpoints", block)
		}
		if got := f.Servers["s"].AuthMode(); got != AuthOAuthConfigured {
			t.Errorf("%s: AuthMode = %q, want %q", block, got, AuthOAuthConfigured)
		}
	}
}

// Each mistake in a client metadata document block reports exactly one error,
// including the combinations the clientId rules would also catch.
func TestClientMetadataURLProblemsReportOneErrorEach(t *testing.T) {
	cases := []struct {
		name string
		o    OAuth
		want string
	}{
		{"not https", OAuth{ClientMetadataURL: "http://example.org/doc"}, "must be an https URL with a host"},
		{"no host", OAuth{ClientMetadataURL: "https:///doc"}, "must be an https URL with a host"},
		{"a port and no host", OAuth{ClientMetadataURL: "https://:443/doc"}, "must be an https URL with a host"},
		{"not a URL", OAuth{ClientMetadataURL: "https://exa mple.org/doc"}, "must be an https URL with a host"},
		{"no path", OAuth{ClientMetadataURL: "https://example.org"}, `path other than "/"`},
		{"root path", OAuth{ClientMetadataURL: "https://example.org/"}, `path other than "/"`},
		{"dot segment", OAuth{ClientMetadataURL: "https://example.org/a/./doc"}, `"." or ".." path segment`},
		{"dotdot segment", OAuth{ClientMetadataURL: "https://example.org/a/../doc"}, `"." or ".." path segment`},
		{"encoded dot segment", OAuth{ClientMetadataURL: "https://example.org/a/%2E%2e/doc"}, `"." or ".." path segment`},
		{"userinfo", OAuth{ClientMetadataURL: "https://u:p@example.org/doc"}, "user name or password"},
		{"fragment", OAuth{ClientMetadataURL: "https://example.org/doc#x"}, "fragment"},
		{"empty fragment", OAuth{ClientMetadataURL: "https://example.org/doc#"}, "fragment"},
		{"with clientId", OAuth{ClientMetadataURL: cimdURL, ClientID: "id"}, "cannot both be set"},
		{"with a secret", OAuth{ClientMetadataURL: cimdURL, ClientSecret: "s"}, "has no secret"},
		{"with both endpoints", OAuth{ClientMetadataURL: cimdURL, AuthorizeURL: "https://a.example.com/a", TokenURL: "https://a.example.com/t"}, "always discovered"},
		{"with one endpoint", OAuth{ClientMetadataURL: cimdURL, AuthorizeURL: "https://a.example.com/a"}, "always discovered"},
		{"with an http endpoint", OAuth{ClientMetadataURL: cimdURL, TokenURL: "http://a.example.com/t"}, "always discovered"},
		{"basic", OAuth{ClientMetadataURL: cimdURL, ClientAuthMethod: "basic"}, `must be "none" or absent`},
		{"post", OAuth{ClientMetadataURL: cimdURL, ClientAuthMethod: "post"}, `must be "none" or absent`},
		{"unknown method", OAuth{ClientMetadataURL: cimdURL, ClientAuthMethod: "jwt"}, `must be "post", "basic", or "none"`},
		{"resource in extraParams", OAuth{ClientMetadataURL: cimdURL, ExtraParams: map[string]string{"resource": "https://x"}}, `cannot set "resource"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := tc.o.problems("s")
			if len(errs) != 1 {
				t.Fatalf("got %d errors, want 1: %v", len(errs), errs)
			}
			if !strings.Contains(errs[0].Error(), tc.want) {
				t.Errorf("error %q does not contain %q", errs[0], tc.want)
			}
		})
	}
}

// The callback rules hold for both kinds of configured client.
func TestClientMetadataURLKeepsTheCallbackRules(t *testing.T) {
	msg := loadErr(t, `{"servers":{"s":{"url":"https://e.example.com/mcp","oauth":{"clientMetadataUrl":"`+cimdURL+`","callbackHost":"::1"}}}}`)
	if !strings.Contains(msg, `callbackHost must be "127.0.0.1" or "localhost"`) {
		t.Errorf("error %q does not refuse the callback host", msg)
	}
}

// The message for a block with no client names both ways of naming one, and
// is the only one.
func TestMissingClientNamesTheMetadataDocument(t *testing.T) {
	errs := (&OAuth{Scopes: []string{"a"}}).problems("s")
	if len(errs) != 1 {
		t.Fatalf("got %d errors, want 1: %v", len(errs), errs)
	}
	if msg := errs[0].Error(); !strings.Contains(msg, "oauth.clientId is required") || !strings.Contains(msg, "oauth.clientMetadataUrl") {
		t.Errorf("error %q does not name both clientId and clientMetadataUrl", msg)
	}
}
