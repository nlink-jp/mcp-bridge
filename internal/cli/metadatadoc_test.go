package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nlink-jp/mcp-bridge/internal/config"
	"github.com/nlink-jp/mcp-bridge/internal/oauth"
)

// The document URL is never fetched by this fake authorization server, and
// the login's own check of it only warns when it cannot be reached.
const testDocumentURL = "https://client-metadata.invalid/mcp-bridge/client.json"

// cimdLike is an MCP server and an authorization server that accepts client
// metadata documents and ties its responses to itself with iss.
type cimdLike struct {
	*httptest.Server

	mu         sync.Mutex
	authorize  url.Values
	tokenForms []url.Values
}

func newCIMDLike(t *testing.T) *cimdLike {
	t.Helper()
	c := &cimdLike{}
	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, doc any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(doc)
	}
	mux.HandleFunc("/api/v1/mcp", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+c.URL+`/.well-known/oauth-protected-resource/api/v1/mcp"`)
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("/.well-known/oauth-protected-resource/api/v1/mcp", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"resource":              c.URL + "/api/v1/mcp",
			"authorization_servers": []string{c.URL + "/api/oauth"},
			"scopes_supported":      []string{"access_as_user", "findings:read"},
		})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server/api/oauth", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"issuer":                                c.URL + "/api/oauth",
			"authorization_endpoint":                c.URL + "/api/oauth/authorize",
			"token_endpoint":                        c.URL + "/api/oauth/token",
			"client_id_metadata_document_supported": true,
			"authorization_response_iss_parameter_supported": true,
			"token_endpoint_auth_methods_supported":          []string{"none"},
			"code_challenge_methods_supported":               []string{"S256"},
		})
	})
	mux.HandleFunc("/api/oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		c.mu.Lock()
		c.authorize = q
		c.mu.Unlock()
		back, _ := url.Parse(q.Get("redirect_uri"))
		back.RawQuery = url.Values{"state": {q.Get("state")}, "code": {"the-code"}, "iss": {c.URL + "/api/oauth"}}.Encode()
		http.Redirect(w, r, back.String(), http.StatusFound)
	})
	mux.HandleFunc("/api/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		c.mu.Lock()
		c.tokenForms = append(c.tokenForms, r.PostForm)
		c.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"fresh-token","refresh_token":"next-refresh","token_type":"Bearer","expires_in":3600}`)
	})
	c.Server = httptest.NewServer(mux)
	t.Cleanup(c.Close)
	return c
}

func (c *cimdLike) lastTokenForm(t *testing.T) url.Values {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.tokenForms) == 0 {
		t.Fatal("the token endpoint was never called")
	}
	return c.tokenForms[len(c.tokenForms)-1]
}

// Through the commands: a login with the document as the client, and then a
// session that renews from what that login stored — no hand-written result
// in between, so a field the login forgets to store shows here.
func TestLoginAndSessionWithAClientMetadataDocument(t *testing.T) {
	c := newCIMDLike(t)
	mcpURL := c.URL + "/api/v1/mcp"
	cfg := writeConfig(t, fmt.Sprintf(`{"servers":{"tracker":{"url":%q,"oauth":{
		"clientMetadataUrl":%q,"scopes":["access_as_user","offline_access"]}}}}`, mcpURL, testDocumentURL))

	var out bytes.Buffer
	if err := Login(LoginOptions{ConfigPath: cfg, Server: "tracker", Out: &out, OpenBrowser: followInBrowser}); err != nil {
		t.Fatalf("Login: %v\n%s", err, out.String())
	}
	for param, want := range map[string]string{"client_id": testDocumentURL, "resource": mcpURL, "scope": "access_as_user offline_access"} {
		if got := c.authorize.Get(param); got != want {
			t.Errorf("authorization %s = %q, want %q", param, got, want)
		}
	}
	for _, want := range []string{
		"Client: " + testDocumentURL + " (Client ID Metadata Document)",
		"Resource: " + mcpURL,
		"Warning: could not fetch the client metadata document",
		"Logged in to tracker.",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}

	// The access token expires; the session renews it.
	tokensPath, _ := config.TokensPath("tracker")
	stored, err := oauth.LoadTokens(tokensPath)
	if err != nil {
		t.Fatal(err)
	}
	stored.ExpiresAt = time.Now().Add(-time.Minute).Unix()
	if err := oauth.SaveTokens(tokensPath, stored); err != nil {
		t.Fatal(err)
	}

	srv, err := loadServer(cfg, "tracker")
	if err != nil {
		t.Fatal(err)
	}
	provider, err := oauthProvider(srv, "tracker", &bytes.Buffer{})
	if err != nil {
		t.Fatalf("oauthProvider: %v", err)
	}
	if _, err := provider.Token(); err != nil {
		t.Fatal(err)
	}
	form := c.lastTokenForm(t)
	for param, want := range map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": "next-refresh",
		"client_id":     testDocumentURL,
		"resource":      mcpURL,
	} {
		if got := form.Get(param); got != want {
			t.Errorf("renewal %s = %q, want %q", param, got, want)
		}
	}
	if form.Has("client_secret") {
		t.Error("the renewal carries a client secret")
	}
}

// A stored result for another client, or one without a resource, is from a
// login made before the configuration named this document.
func TestSessionWithAClientMetadataDocumentNeedsItsOwnLogin(t *testing.T) {
	cases := map[string]string{
		"another client": `{"token_url":"https://login.example.com/token","client_id":"entra-client","resource":"https://e.example.com/mcp"}`,
		"no resource":    `{"token_url":"https://login.example.com/token","client_id":"` + testDocumentURL + `"}`,
	}
	for name, stored := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := writeConfig(t, `{"servers":{"tracker":{"url":"https://e.example.com/mcp","oauth":{"clientMetadataUrl":"`+testDocumentURL+`"}}}}`)
			srv, err := loadServer(cfg, "tracker")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := config.EnsureStateDir("tracker"); err != nil {
				t.Fatal(err)
			}
			discoveryPath, _ := config.DiscoveryPath("tracker")
			if err := os.WriteFile(discoveryPath, []byte(stored), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err = oauthProvider(srv, "tracker", &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), `run "mcp-bridge login tracker"`) {
				t.Errorf("err = %v, want it to ask for a login", err)
			}
		})
	}
}

// The other way round: a configuration that no longer names the document
// does not renew the document's login as another client, without its
// resource.
func TestOtherClientsDoNotTakeOverADocumentLogin(t *testing.T) {
	for name, block := range map[string]string{
		"discover and register": `{}`,
		"a client id":           `{"clientId":"entra-client"}`,
	} {
		t.Run(name, func(t *testing.T) {
			cfg := writeConfig(t, `{"servers":{"tracker":{"url":"https://e.example.com/mcp","oauth":`+block+`}}}`)
			srv, err := loadServer(cfg, "tracker")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := config.EnsureStateDir("tracker"); err != nil {
				t.Fatal(err)
			}
			discoveryPath, _ := config.DiscoveryPath("tracker")
			stored := `{"token_url":"https://login.example.com/token","client_id":"` + testDocumentURL + `","resource":"https://e.example.com/mcp"}`
			if err := os.WriteFile(discoveryPath, []byte(stored), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err = oauthProvider(srv, "tracker", &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), "made with a client metadata document") {
				t.Errorf("err = %v, want it to ask for a login", err)
			}
		})
	}
}
