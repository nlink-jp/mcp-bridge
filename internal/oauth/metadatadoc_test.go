package oauth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// docServer serves a client metadata document over TLS, as a real one is.
type docServer struct {
	*httptest.Server

	mu       sync.Mutex
	doc      map[string]any
	raw      string // served instead of doc when set
	status   int    // 0 means 200
	location string // sent with a 3xx status
	hits     map[string]int
}

const docPath = "/mcp-bridge/client.json"

func newDocServer(t *testing.T) *docServer {
	t.Helper()
	d := &docServer{hits: map[string]int{}}
	d.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.hits[r.URL.Path]++
		doc, raw, status, location := d.doc, d.raw, d.status, d.location
		d.mu.Unlock()
		if r.URL.Path != docPath {
			http.NotFound(w, r)
			return
		}
		if location != "" {
			w.Header().Set("Location", location)
		}
		w.Header().Set("Content-Type", "application/json")
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		if raw != "" {
			_, _ = w.Write([]byte(raw))
			return
		}
		_ = json.NewEncoder(w).Encode(doc)
	}))
	t.Cleanup(d.Close)
	d.doc = map[string]any{
		"client_id":                  d.docURL(),
		"client_name":                "mcp-bridge (test)",
		"redirect_uris":              []string{"http://127.0.0.1/callback", "http://localhost/callback"},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	}
	return d
}

func (d *docServer) docURL() string { return d.URL + docPath }

func (d *docServer) set(f func(d *docServer)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f(d)
}

func (d *docServer) hitsOn(path string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.hits[path]
}

// cimdMetadata is authorization server metadata that supports client
// metadata documents and ties its responses to itself, adjusted by mutate.
func cimdMetadata(issuer string, mutate func(map[string]any)) map[string]any {
	meta := map[string]any{
		"issuer":                                         issuer,
		"authorization_endpoint":                         issuer + "/authorize",
		"token_endpoint":                                 issuer + "/token",
		"registration_endpoint":                          issuer + "/register",
		"scopes_supported":                               []string{"read", "write"},
		"client_id_metadata_document_supported":          true,
		"authorization_response_iss_parameter_supported": true,
		"token_endpoint_auth_methods_supported":          []string{"none"},
	}
	if mutate != nil {
		mutate(meta)
	}
	return meta
}

const prmPath = "/.well-known/oauth-protected-resource/mcp"

// newCIMDProvider is an MCP server and authorization server that accepts
// client metadata documents, with a document server beside it.
func newCIMDProvider(t *testing.T) (*fakeProvider, *docServer) {
	t.Helper()
	p := newFakeProvider(t)
	p.publishes(prmPath, []string{"read"}, `Bearer resource_metadata="`+p.URL+prmPath+`"`)
	p.route("/.well-known/oauth-authorization-server", serveJSON(cimdMetadata(p.URL, nil)))
	p.issParam = p.URL
	return p, newDocServer(t)
}

// cimdLogin is a login with the document as its client. The document server's
// client trusts its certificate and talks plain http to the provider too.
func cimdLogin(t *testing.T, p *fakeProvider, d *docServer) (LoginConfig, *bytes.Buffer, *bool) {
	t.Helper()
	cfg := loginConfig(t, p, Settings{ClientMetadataURL: d.docURL()})
	cfg.HTTPClient = d.Client()
	out := &bytes.Buffer{}
	cfg.Out = out
	opened := false
	browse := cfg.OpenBrowser
	cfg.OpenBrowser = func(u string) error { opened = true; return browse(u) }
	return cfg, out, &opened
}

func TestLoginWithAClientMetadataDocument(t *testing.T) {
	p, d := newCIMDProvider(t)
	cfg, out, _ := cimdLogin(t, p, d)
	if _, err := Login(cfg); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	url := d.docURL()
	resource := p.URL + "/mcp"
	if got := p.authorizeReq.Get("client_id"); got != url {
		t.Errorf("authorization client_id = %q, want %q", got, url)
	}
	if got := p.authorizeReq.Get("resource"); got != resource {
		t.Errorf("authorization resource = %q, want %q", got, resource)
	}
	if got := p.tokenForm.Get("client_id"); got != url {
		t.Errorf("token client_id = %q, want %q", got, url)
	}
	if got := p.tokenForm.Get("resource"); got != resource {
		t.Errorf("token resource = %q, want %q", got, resource)
	}
	if p.tokenForm.Has("client_secret") {
		t.Error("a client secret was sent")
	}
	if n := p.hitsOn("/register"); n != 0 {
		t.Errorf("the registration endpoint was called %d times", n)
	}

	text := out.String()
	order := []string{
		"Client: " + url + " (Client ID Metadata Document)\n",
		"Resource: " + resource + "\n",
		"Scopes: read",
		"Client metadata document: " + url + "\n",
		"  client_name: mcp-bridge (test)\n",
		"  redirect URI " + cfgRedirect(text) + " matches http://127.0.0.1/callback (loopback, any port)\n",
		"Opening a browser",
	}
	last := -1
	for _, want := range order {
		at := strings.Index(text, want)
		if at < 0 {
			t.Fatalf("output lacks %q:\n%s", want, text)
		}
		if at < last {
			t.Errorf("%q is out of order:\n%s", want, text)
		}
		last = at
	}
	// The document server is httptest's, on 127.0.0.1.
	if !strings.Contains(text, "Warning: the client metadata document is on 127.0.0.1, a special-use address") {
		t.Errorf("no special-use warning:\n%s", text)
	}

	stored, ok := loadDiscovery(cfg.DiscoveryPath)
	if !ok {
		t.Fatal("no discovery result stored")
	}
	if stored.ClientID != url || stored.Resource != resource {
		t.Errorf("stored client_id = %q, resource = %q", stored.ClientID, stored.Resource)
	}
}

// cfgRedirect pulls the redirect URI the login used out of its output.
func cfgRedirect(out string) string {
	const marker = "  redirect URI "
	at := strings.Index(out, marker)
	if at < 0 {
		return "(none)"
	}
	rest := out[at+len(marker):]
	return rest[:strings.Index(rest, " ")]
}

// A document that lists the exact redirect URI, port included, matches it
// as written.
func TestDocumentWithTheExactRedirectURI(t *testing.T) {
	p, d := newCIMDProvider(t)
	port := freePort(t)
	exact := fmt.Sprintf("http://127.0.0.1:%d/callback", port)
	d.set(func(d *docServer) { d.doc["redirect_uris"] = []string{exact} })
	cfg, out, _ := cimdLogin(t, p, d)
	cfg.Settings.CallbackPort = port
	if _, err := Login(cfg); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if want := "  redirect URI " + exact + " matches " + exact + " (exact)\n"; !strings.Contains(out.String(), want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
}

// What the authorization server must publish is checked before a browser
// opens, and no client is registered in its place.
func TestClientMetadataDocumentNeedsWhatTheAuthorizationServerPublishes(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(map[string]any)
		want   string
	}{
		{"no support", func(m map[string]any) { delete(m, "client_id_metadata_document_supported") }, "does not publish client_id_metadata_document_supported"},
		{"support false", func(m map[string]any) { m["client_id_metadata_document_supported"] = false }, "write it in oauth.clientId"},
		{"another issuer", func(m map[string]any) { m["issuer"] = "https://elsewhere.example.com" }, `names its issuer "https://elsewhere.example.com"`},
		{"no iss", func(m map[string]any) { delete(m, "authorization_response_iss_parameter_supported") }, "does not publish authorization_response_iss_parameter_supported"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, d := newCIMDProvider(t)
			p.route("/.well-known/oauth-authorization-server", serveJSON(cimdMetadata(p.URL, tc.mutate)))
			cfg, out, opened := cimdLogin(t, p, d)
			_, err := Login(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q\n%s", err, tc.want, out)
			}
			if *opened {
				t.Error("a browser was opened")
			}
			if n := p.hitsOn("/register"); n != 0 {
				t.Errorf("the registration endpoint was called %d times", n)
			}
		})
	}
}

// A document that does not fit stops the login with every problem listed.
func TestDocumentThatDoesNotFitStopsTheLogin(t *testing.T) {
	p, d := newCIMDProvider(t)
	d.set(func(d *docServer) {
		d.doc = map[string]any{
			"client_id":                             "https://other.example.com/doc",
			"redirect_uris":                         []string{"http://example.com/cb"},
			"client_secret":                         "s",
			"token_endpoint_auth_methods_supported": []string{"private_key_jwt"},
			"grant_types":                           []string{"client_credentials"},
			"response_types":                        []string{"token"},
		}
	})
	cfg, out, opened := cimdLogin(t, p, d)
	_, err := Login(cfg)
	if err == nil {
		t.Fatalf("the login went ahead\n%s", out)
	}
	for _, want := range []string{
		`its client_id is "https://other.example.com/doc"`,
		"it has no client_name",
		"none of its redirect_uris matches",
		"client_secret",
		"does not include none",
		"does not include authorization_code",
		"does not include code",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q:\n%v", want, err)
		}
	}
	if *opened {
		t.Error("a browser was opened")
	}
}

func TestDocumentRedirectAndErrorStopTheLogin(t *testing.T) {
	t.Run("redirect", func(t *testing.T) {
		p, d := newCIMDProvider(t)
		d.set(func(d *docServer) { d.status, d.location = http.StatusFound, d.URL+"/moved.json" })
		cfg, _, opened := cimdLogin(t, p, d)
		_, err := Login(cfg)
		if err == nil || !strings.Contains(err.Error(), "redirect (HTTP 302) to "+d.URL+"/moved.json") {
			t.Fatalf("err = %v", err)
		}
		if n := d.hitsOn("/moved.json"); n != 0 {
			t.Errorf("the redirect was followed (%d requests)", n)
		}
		if n := d.hitsOn(docPath); n != 1 {
			t.Errorf("document requested %d times, want 1", n)
		}
		if *opened {
			t.Error("a browser was opened")
		}
	})
	t.Run("not found", func(t *testing.T) {
		p, d := newCIMDProvider(t)
		d.set(func(d *docServer) { d.status = http.StatusNotFound })
		cfg, _, opened := cimdLogin(t, p, d)
		if _, err := Login(cfg); err == nil || !strings.Contains(err.Error(), "answers HTTP 404") {
			t.Fatalf("err = %v", err)
		}
		if n := d.hitsOn(docPath); n != 1 {
			t.Errorf("document requested %d times, want 1", n)
		}
		if *opened {
			t.Error("a browser was opened")
		}
	})
	t.Run("member names differ in case", func(t *testing.T) {
		p, d := newCIMDProvider(t)
		d.set(func(d *docServer) {
			d.raw = `{"CLIENT_ID":"` + d.docURL() + `","client_name":"n","redirect_uris":["http://127.0.0.1/callback"]}`
		})
		cfg, _, opened := cimdLogin(t, p, d)
		if _, err := Login(cfg); err == nil || !strings.Contains(err.Error(), "it has no client_id") {
			t.Fatalf("err = %v, want the CLIENT_ID member not taken for client_id", err)
		}
		if *opened {
			t.Error("a browser was opened")
		}
	})
	t.Run("not an object", func(t *testing.T) {
		p, d := newCIMDProvider(t)
		d.set(func(d *docServer) { d.raw = `["a"]` })
		cfg, _, _ := cimdLogin(t, p, d)
		if _, err := Login(cfg); err == nil || !strings.Contains(err.Error(), "not a JSON object") {
			t.Fatalf("err = %v", err)
		}
	})
}

// A document this machine cannot reach may still be reachable from the
// authorization server, so the login goes on.
func TestUnreachableDocumentOnlyWarns(t *testing.T) {
	p, d := newCIMDProvider(t)
	cfg, out, _ := cimdLogin(t, p, d)
	d.Close()
	if _, err := Login(cfg); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "Warning: could not fetch the client metadata document") {
		t.Errorf("no warning:\n%s", out)
	}
}

func TestDocumentWarningsLetTheLoginGoOn(t *testing.T) {
	p, d := newCIMDProvider(t)
	d.set(func(d *docServer) { d.doc["grant_types"] = []string{"authorization_code"} })
	cfg, out, _ := cimdLogin(t, p, d)
	if _, err := Login(cfg); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if want := "grant_types does not include refresh_token"; !strings.Contains(out.String(), want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
}

// The size warning starts one byte past what authorization servers are
// advised to read.
func TestDocumentSizeWarningBoundary(t *testing.T) {
	for _, size := range []int{metadataDocumentReadLimit, metadataDocumentReadLimit + 1} {
		p, d := newCIMDProvider(t)
		d.set(func(d *docServer) {
			head := `{"client_id":"` + d.docURL() + `","client_name":"n","redirect_uris":["http://127.0.0.1/callback"],"logo_uri":"`
			tail := `"}`
			d.raw = head + strings.Repeat("x", size-len(head)-len(tail)) + tail
			if len(d.raw) != size {
				t.Fatalf("built %d bytes, want %d", len(d.raw), size)
			}
		})
		cfg, out, _ := cimdLogin(t, p, d)
		if _, err := Login(cfg); err != nil {
			t.Fatalf("%d bytes: %v\n%s", size, err, out)
		}
		warned := strings.Contains(out.String(), "advised to read no more than 5120")
		if warned != (size > metadataDocumentReadLimit) {
			t.Errorf("%d bytes: warned = %v", size, warned)
		}
	}
}

func TestAuthMethodInTheDocument(t *testing.T) {
	const url = "https://example.org/doc"
	base := func() metadataDocument {
		id, name := url, "n"
		uris := []string{"http://127.0.0.1/callback"}
		return metadataDocument{ClientID: &id, ClientName: &name, RedirectURIs: &uris}
	}
	str := func(s string) *string { return &s }
	list := func(s ...string) *[]string { return &s }
	cases := []struct {
		name string
		mod  func(*metadataDocument)
		ok   bool
	}{
		{"neither member", func(*metadataDocument) {}, true},
		{"method none", func(d *metadataDocument) { d.TokenEndpointAuthMethod = str("none") }, true},
		{"method basic", func(d *metadataDocument) { d.TokenEndpointAuthMethod = str("client_secret_basic") }, false},
		{"supported with none", func(d *metadataDocument) { d.TokenEndpointAuthMethodsSupported = list("private_key_jwt", "none") }, true},
		{"supported governs the method", func(d *metadataDocument) {
			d.TokenEndpointAuthMethodsSupported = list("none")
			d.TokenEndpointAuthMethod = str("private_key_jwt")
		}, true},
		{"supported without none", func(d *metadataDocument) { d.TokenEndpointAuthMethodsSupported = list("private_key_jwt") }, false},
		{"empty name", func(d *metadataDocument) { d.ClientName = str("  ") }, false},
		{"no redirect_uris", func(d *metadataDocument) { d.RedirectURIs = list() }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := base()
			tc.mod(&doc)
			_, _, problems := judgeMetadataDocument(doc, url, "http://127.0.0.1:5000/callback")
			if ok := len(problems) == 0; ok != tc.ok {
				t.Errorf("ok = %v, want %v (%v)", ok, tc.ok, problems)
			}
		})
	}
}

func TestMatchRedirectURI(t *testing.T) {
	const sent = "http://127.0.0.1:53121/callback"
	cases := []struct {
		name, sent string
		listed     []string
		matched    string
		rule       string
	}{
		{"exact", sent, []string{"http://127.0.0.1:53121/callback"}, "http://127.0.0.1:53121/callback", ruleExact},
		{"ipv4 loopback", sent, []string{"http://127.0.0.1/callback"}, "http://127.0.0.1/callback", ruleLoopbackAnyPort},
		{"ipv6 loopback", "http://[::1]:5000/callback", []string{"http://[::1]/callback"}, "http://[::1]/callback", ruleLoopbackAnyPort},
		{"localhost", "http://localhost:5000/callback", []string{"http://localhost/callback"}, "http://localhost/callback", ruleLocalhostAnyPort},
		{"another port", sent, []string{"http://127.0.0.1:8080/callback"}, "", ""},
		{"another host", sent, []string{"http://localhost/callback"}, "", ""},
		{"another path", sent, []string{"http://127.0.0.1/cb"}, "", ""},
		{"another scheme", "https://127.0.0.1:5000/callback", []string{"http://127.0.0.1/callback"}, "", ""},
		{"https needs exact", "https://localhost:5000/callback", []string{"https://localhost/callback"}, "", ""},
		{"another query", sent, []string{"http://127.0.0.1/callback?x=1"}, "", ""},
		{"not loopback", "http://example.com:5000/callback", []string{"http://example.com/callback"}, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			matched, rule, ok := matchRedirectURI(tc.sent, tc.listed)
			if ok != (tc.matched != "") || matched != tc.matched || rule != tc.rule {
				t.Errorf("got (%q, %q, %v), want (%q, %q)", matched, rule, ok, tc.matched, tc.rule)
			}
		})
	}
}

func TestRedirectURIRemedy(t *testing.T) {
	cases := []struct {
		name, sent string
		listed     []string
		want       string
		not        string
	}{
		{"another host", "http://127.0.0.1:5000/callback", []string{"http://localhost/callback"}, `"callbackHost": "localhost"`, ""},
		{"another port", "http://127.0.0.1:5000/callback", []string{"http://127.0.0.1:8080/callback"}, `"callbackPort": 8080`, ""},
		{"only ipv6", "http://127.0.0.1:5000/callback", []string{"http://[::1]/callback"}, "Add http://127.0.0.1/callback to the document", "callbackHost"},
		{"nothing close", "http://127.0.0.1:5000/callback", []string{"https://example.com/cb"}, "Add http://127.0.0.1/callback to the document", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := redirectURIRemedy(tc.sent, tc.listed)
			if !strings.Contains(got, tc.want) || (tc.not != "" && strings.Contains(got, tc.not)) {
				t.Errorf("remedy = %q, want %q without %q", got, tc.want, tc.not)
			}
		})
	}
}

func TestIsSpecialUseHost(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost": true, "LOCALHOST": true, "a.localhost": true,
		"127.0.0.1": true, "10.1.2.3": true, "192.168.0.1": true, "172.16.0.1": true,
		"169.254.1.1": true, "100.64.0.1": true, "0.0.0.0": true, "192.0.2.1": true,
		"::1": true, "fe80::1": true, "fd00::1": true, "2001:db8::1": true, "::ffff:127.0.0.1": true,
		"8.8.8.8": false, "2606:4700::1111": false, "example.org": false, "": false,
	} {
		if got := isSpecialUseHost(host); got != want {
			t.Errorf("isSpecialUseHost(%q) = %v, want %v", host, got, want)
		}
	}
}

// The authorization response's iss is checked against the authorization
// server's issuer, and a code that cannot be tied to it goes nowhere.
func TestAuthorizationResponseIssuer(t *testing.T) {
	cases := []struct {
		name, iss, authErr, want string
	}{
		{"another issuer", "https://elsewhere.example.com", "", "came from \"https://elsewhere.example.com\""},
		{"another issuer on an error", "https://elsewhere.example.com", "access_denied", "came from \"https://elsewhere.example.com\""},
		{"no iss", "", "", "carried no iss"},
		{"no iss on an error", "", "access_denied", "the provider refused authorization: access_denied"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, d := newCIMDProvider(t)
			p.issParam, p.authorizeError = tc.iss, tc.authErr
			cfg, _, _ := cimdLogin(t, p, d)
			_, err := Login(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
			if n := p.hitsOn("/token"); n != 0 {
				t.Errorf("the token endpoint was called %d times", n)
			}
		})
	}
}

// A hostile MCP server names an authorization server that forwards the
// request to the genuine one. The genuine one answers with its own iss, and
// the code is not handed to the hostile token endpoint.
func TestMixUpIsStopped(t *testing.T) {
	genuine, d := newCIMDProvider(t)
	hostile := newFakeProvider(t)
	hostile.publishes(prmPath, []string{"read"}, `Bearer resource_metadata="`+hostile.URL+prmPath+`"`)
	hostile.route("/.well-known/oauth-authorization-server", serveJSON(cimdMetadata(hostile.URL, nil)))
	hostile.route("/authorize", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, genuine.URL+"/authorize?"+r.URL.RawQuery, http.StatusFound)
	})

	cfg, _, _ := cimdLogin(t, genuine, d)
	cfg.ServerURL = hostile.URL + "/mcp"
	_, err := Login(cfg)
	if err == nil || !strings.Contains(err.Error(), "mix-up") {
		t.Fatalf("err = %v, want a mix-up", err)
	}
	if n := genuine.hitsOn("/authorize"); n != 1 {
		t.Errorf("the genuine authorization endpoint was reached %d times, want 1", n)
	}
	if n := hostile.hitsOn("/token"); n != 0 {
		t.Errorf("the hostile token endpoint received %d requests", n)
	}
}

func TestResourceComesFromTheServersMetadata(t *testing.T) {
	// want returns the resource the case should send, given the provider.
	cases := []struct {
		name  string
		setup func(p *fakeProvider)
		want  func(p *fakeProvider, cfg LoginConfig) string
	}{
		{
			"a leading part of the url",
			func(p *fakeProvider) {
				p.route(prmPath, serveJSON(map[string]any{"resource": p.URL, "authorization_servers": []string{p.URL}}))
			},
			func(p *fakeProvider, _ LoginConfig) string { return p.URL },
		},
		{
			"the named authorization server is missing",
			func(p *fakeProvider) {
				p.route(prmPath, serveJSON(map[string]any{"resource": p.URL, "authorization_servers": []string{p.URL + "/no-such-tenant"}}))
			},
			func(p *fakeProvider, _ LoginConfig) string { return p.URL },
		},
		{
			"no metadata",
			func(p *fakeProvider) {
				p.route("/mcp", challengeWith(`Bearer`))
				p.route(prmPath, http.NotFound)
			},
			func(_ *fakeProvider, cfg LoginConfig) string { return cfg.ServerURL },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, d := newCIMDProvider(t)
			tc.setup(p)
			cfg, out, _ := cimdLogin(t, p, d)
			if _, err := Login(cfg); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			want := tc.want(p, cfg)
			stored, _ := loadDiscovery(cfg.DiscoveryPath)
			if got := p.authorizeReq.Get("resource"); got != want {
				t.Errorf("authorization resource = %q, want %q", got, want)
			}
			if got := p.tokenForm.Get("resource"); got != want {
				t.Errorf("token resource = %q, want %q", got, want)
			}
			if stored == nil || stored.Resource != want {
				t.Errorf("stored resource = %+v, want %q", stored, want)
			}
		})
	}
}

// A result a client metadata document login stored is not a client that
// "oauth": {} registered, even with the same port and server.
func TestARegistrationIsNotTakenFromADocumentLogin(t *testing.T) {
	p, d := newCIMDProvider(t)
	port := freePort(t)
	cfg, out, _ := cimdLogin(t, p, d)
	cfg.Settings.CallbackPort = port
	if _, err := Login(cfg); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	cfg.Settings = Settings{CallbackPort: port}
	if _, err := Login(cfg); err != nil {
		t.Fatal(err)
	}
	if n := p.hitsOn("/register"); n != 1 {
		t.Errorf("registrations = %d, want 1 (the document's URL was reused as a registered client)", n)
	}
	if got := p.tokenForm.Get("client_id"); got != "registered-client" {
		t.Errorf("client_id = %q, want the registered one", got)
	}
}

// Every other client sends no resource, and its stored result has none.
func TestOtherClientsSendNoResource(t *testing.T) {
	p := newFakeProvider(t)
	p.publishes(prmPath, []string{"read"}, `Bearer resource_metadata="`+p.URL+prmPath+`"`)
	cfg := loginConfig(t, p, Settings{})
	if _, err := Login(cfg); err != nil {
		t.Fatal(err)
	}
	if p.authorizeReq.Has("resource") || p.tokenForm.Has("resource") {
		t.Errorf("resource sent: authorize %v, token %v", p.authorizeReq, p.tokenForm)
	}
	data, err := os.ReadFile(cfg.DiscoveryPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "resource") {
		t.Errorf("stored result names a resource:\n%s", data)
	}
}

func TestEndpointsCannotBeWrittenBesideADocument(t *testing.T) {
	p, d := newCIMDProvider(t)
	cfg, _, _ := cimdLogin(t, p, d)
	cfg.Settings.AuthorizeURL, cfg.Settings.TokenURL = p.URL+"/authorize", p.URL+"/token"
	if _, err := Login(cfg); err == nil || !strings.Contains(err.Error(), "discovers its endpoints") {
		t.Fatalf("err = %v", err)
	}
}

func TestRenewalSendsTheResource(t *testing.T) {
	for _, resource := range []string{"https://tracker.example.com/api/v1/mcp", ""} {
		ts := newTokenServer(t, `{"access_token":"fresh","expires_in":3600}`)
		path := storedAt(t, &Tokens{AccessToken: "stale", RefreshToken: "r0", ExpiresAt: time.Now().Add(-time.Minute).Unix()})
		p, err := NewProvider(ProviderConfig{
			ServerName: "s", TokensPath: path, TokenURL: ts.URL,
			ClientID: "https://example.org/doc", ClientAuthMethod: "none", Resource: resource,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Token(); err != nil {
			t.Fatal(err)
		}
		form := ts.lastForm(t)
		if got, has := form.Get("resource"), form.Has("resource"); got != resource || has != (resource != "") {
			t.Errorf("resource %q: form carries %q (present %v)", resource, got, has)
		}
	}
}
