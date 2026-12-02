package oauth

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// metadataDocumentReadLimit is how much of a client metadata document an
// authorization server is advised to read (draft-ietf-oauth-client-id-
// metadata-document §10.11). A larger document is read here, with a warning.
const metadataDocumentReadLimit = 5 * 1024

// metadataDocument is the part of a Client ID Metadata Document this check
// looks at. Pointers tell an absent member from an empty one; unknown members
// are ignored, as the document is someone else's to extend.
type metadataDocument struct {
	ClientID                          *string         `json:"client_id"`
	ClientName                        *string         `json:"client_name"`
	RedirectURIs                      *[]string       `json:"redirect_uris"`
	ClientSecret                      json.RawMessage `json:"client_secret"`
	ClientSecretExpiresAt             json.RawMessage `json:"client_secret_expires_at"`
	TokenEndpointAuthMethodsSupported *[]string       `json:"token_endpoint_auth_methods_supported"`
	TokenEndpointAuthMethod           *string         `json:"token_endpoint_auth_method"`
	GrantTypes                        *[]string       `json:"grant_types"`
	ResponseTypes                     *[]string       `json:"response_types"`
}

// metadataDocumentMembers are the member names metadataDocument reads, as
// the authorization server matches them: exactly, case included.
var metadataDocumentMembers = []string{
	"client_id", "client_name", "redirect_uris", "client_secret", "client_secret_expires_at",
	"token_endpoint_auth_methods_supported", "token_endpoint_auth_method", "grant_types", "response_types",
}

// parseMetadataDocument reads a document's members by their exact names.
// encoding/json matches struct fields regardless of case, which would read
// "CLIENT_ID" as client_id and pass a document the authorization server
// rejects; so only exactly named members reach the struct.
func parseMetadataDocument(body []byte) (metadataDocument, error) {
	var doc metadataDocument
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil {
		return doc, err
	}
	exact := make(map[string]json.RawMessage, len(metadataDocumentMembers))
	for _, name := range metadataDocumentMembers {
		if value, ok := members[name]; ok {
			exact[name] = value
		}
	}
	filtered, err := json.Marshal(exact)
	if err != nil {
		return doc, err
	}
	err = json.Unmarshal(filtered, &doc)
	return doc, err
}

// checkMetadataDocument fetches the client metadata document a login is about
// to name as its client_id and checks it the way the authorization server
// will, before a browser is opened (ADR-0010).
//
// It has to happen here: when the authorization server finds the document
// unusable it shows its own error page and does not return to the client
// (draft §6.1), so a login that went ahead would wait out its time limit
// with nothing to show for it.
//
// A document that does not fit, an answer other than 200, and a redirect all
// stop the login, because the authorization server would fail the same way.
// A request that gets no answer at all only warns: the authorization server
// fetches from its own network and may reach what this machine cannot.
func checkMetadataDocument(client *http.Client, documentURL, redirectURI string, out io.Writer) error {
	if client == nil {
		client = defaultHTTPClient()
	}
	// The authorization server does not follow redirects (draft §6), so
	// neither does this check: a redirect is an answer to report.
	noRedirects := *client
	noRedirects.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	if host := hostOf(documentURL); isSpecialUseHost(host) {
		fmt.Fprintf(out, "Warning: the client metadata document is on %s, a special-use address. Authorization "+
			"servers do not fetch documents from such addresses outside development, so the login will most "+
			"likely be refused there.\n", host)
	}

	req, err := http.NewRequest(http.MethodGet, documentURL, nil)
	if err != nil {
		return fmt.Errorf("the client metadata document URL %s cannot be requested: %w", documentURL, err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := noRedirects.Do(req)
	if err != nil {
		fmt.Fprintf(out, "Warning: could not fetch the client metadata document at %s: %v. "+
			"The authorization server may still reach it; continuing.\n", documentURL, err)
		return nil
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return fmt.Errorf("the client metadata document at %s answers with a redirect (HTTP %d) to %s. "+
			"The authorization server does not follow redirects, so it would refuse the login and not return "+
			"to mcp-bridge. Publish the document at the URL itself, or use the URL it redirects to "+
			"(the document's client_id must then be that URL)",
			documentURL, resp.StatusCode, orDash(resp.Header.Get("Location")))
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("the client metadata document at %s answers HTTP %d. The authorization server "+
			"would get the same and refuse the login without returning to mcp-bridge",
			documentURL, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes+1))
	if err != nil {
		fmt.Fprintf(out, "Warning: could not read the client metadata document at %s: %v. "+
			"The authorization server may still read it; continuing.\n", documentURL, err)
		return nil
	}
	if len(body) > maxMetadataBytes {
		return fmt.Errorf("the client metadata document at %s is larger than %d bytes; "+
			"authorization servers stop reading at about %d", documentURL, maxMetadataBytes, metadataDocumentReadLimit)
	}
	if len(body) > metadataDocumentReadLimit {
		fmt.Fprintf(out, "Warning: the client metadata document at %s is %d bytes. Authorization servers are "+
			"advised to read no more than %d, so some may refuse it.\n",
			documentURL, len(body), metadataDocumentReadLimit)
	}

	doc, err := parseMetadataDocument(body)
	if err != nil {
		return fmt.Errorf("the client metadata document at %s is not a JSON object of the expected shape: %v",
			documentURL, err)
	}

	matched, rule, problems := judgeMetadataDocument(doc, documentURL, redirectURI)
	if len(problems) > 0 {
		return fmt.Errorf("the client metadata document at %s does not fit this login, so the authorization "+
			"server would refuse it and not return to mcp-bridge:\n  - %s",
			documentURL, strings.Join(problems, "\n  - "))
	}

	fmt.Fprintf(out, "Client metadata document: %s\n", documentURL)
	fmt.Fprintf(out, "  client_name: %s\n", *doc.ClientName)
	fmt.Fprintf(out, "  redirect URI %s matches %s (%s)\n", redirectURI, matched, rule)
	if doc.GrantTypes != nil && !contains(*doc.GrantTypes, "refresh_token") {
		fmt.Fprintln(out, "Warning: the document's grant_types does not include refresh_token, so the login "+
			"cannot renew itself and every expiry will need mcp-bridge login again.")
	}
	return nil
}

// judgeMetadataDocument applies the conditions an authorization server
// applies to a client metadata document, and returns every one that fails.
func judgeMetadataDocument(doc metadataDocument, documentURL, redirectURI string) (matched, rule string, problems []string) {
	switch {
	case doc.ClientID == nil:
		problems = append(problems, "it has no client_id; the client_id must be the document's own URL")
	case *doc.ClientID != documentURL:
		problems = append(problems, fmt.Sprintf("its client_id is %q, but it must be the document's own URL, %q, character for character",
			*doc.ClientID, documentURL))
	}

	if doc.ClientName == nil || strings.TrimSpace(*doc.ClientName) == "" {
		problems = append(problems, "it has no client_name")
	}

	switch {
	case doc.RedirectURIs == nil || len(*doc.RedirectURIs) == 0:
		problems = append(problems, "it lists no redirect_uris")
	default:
		var ok bool
		if matched, rule, ok = matchRedirectURI(redirectURI, *doc.RedirectURIs); !ok {
			problems = append(problems, fmt.Sprintf("none of its redirect_uris matches %s, the redirect URI this login uses. It lists: %s. %s",
				redirectURI, strings.Join(*doc.RedirectURIs, ", "), redirectURIRemedy(redirectURI, *doc.RedirectURIs)))
		}
	}

	if len(doc.ClientSecret) > 0 || len(doc.ClientSecretExpiresAt) > 0 {
		problems = append(problems, "it carries client_secret or client_secret_expires_at, which a client metadata document must not")
	}

	// An absent method means none only when both members are absent (draft §5).
	switch {
	case doc.TokenEndpointAuthMethodsSupported != nil:
		if !contains(*doc.TokenEndpointAuthMethodsSupported, "none") {
			problems = append(problems, fmt.Sprintf("its token_endpoint_auth_methods_supported (%s) does not include none, the only method mcp-bridge uses with a client metadata document",
				strings.Join(*doc.TokenEndpointAuthMethodsSupported, ", ")))
		}
	case doc.TokenEndpointAuthMethod != nil && *doc.TokenEndpointAuthMethod != "none":
		problems = append(problems, fmt.Sprintf("its token_endpoint_auth_method is %q, but mcp-bridge uses none with a client metadata document",
			*doc.TokenEndpointAuthMethod))
	}

	if doc.GrantTypes != nil && !contains(*doc.GrantTypes, "authorization_code") {
		problems = append(problems, "its grant_types does not include authorization_code")
	}
	if doc.ResponseTypes != nil && !contains(*doc.ResponseTypes, "code") {
		problems = append(problems, "its response_types does not include code")
	}
	return matched, rule, problems
}

// Rules by which a redirect URI matched one a document lists.
const (
	ruleExact            = "exact"
	ruleLoopbackAnyPort  = "loopback, any port"
	ruleLocalhostAnyPort = "localhost, any port; some authorization servers compare the port for localhost"
)

// matchRedirectURI finds the URI in listed that sent matches: an identical
// one, or a loopback http URI without a port that is the same in everything
// but the port (RFC 8252 §7.3, RFC 9700 §4.1.3, and the draft's §4.2).
func matchRedirectURI(sent string, listed []string) (matched, rule string, ok bool) {
	for _, candidate := range listed {
		if candidate == sent {
			return candidate, ruleExact, true
		}
	}
	s, err := url.Parse(sent)
	if err != nil {
		return "", "", false
	}
	for _, candidate := range listed {
		d, err := url.Parse(candidate)
		if err != nil || d.Scheme != "http" || d.Port() != "" || d.User != nil || d.Fragment != "" {
			continue
		}
		host := strings.ToLower(d.Hostname())
		if !isLoopbackName(host) {
			continue
		}
		if s.Scheme != d.Scheme || strings.ToLower(s.Hostname()) != host ||
			s.EscapedPath() != d.EscapedPath() || s.RawQuery != d.RawQuery {
			continue
		}
		if host == "localhost" {
			return candidate, ruleLocalhostAnyPort, true
		}
		return candidate, ruleLoopbackAnyPort, true
	}
	return "", "", false
}

// redirectURIRemedy says how to make a redirect URI that matched nothing
// match: by the setting that changes the one difference, where there is
// such a setting, or else by listing it in the document.
func redirectURIRemedy(sent string, listed []string) string {
	s, err := url.Parse(sent)
	if err != nil {
		return "Add the redirect URI to the document's redirect_uris."
	}
	for _, candidate := range listed {
		d, err := url.Parse(candidate)
		if err != nil || d.Scheme != s.Scheme || d.EscapedPath() != s.EscapedPath() || d.RawQuery != s.RawQuery {
			continue
		}
		host := strings.ToLower(d.Hostname())
		// callbackHost takes only these two.
		if (host == "127.0.0.1" || host == "localhost") && host != strings.ToLower(s.Hostname()) &&
			(d.Port() == "" || d.Port() == s.Port()) {
			return fmt.Sprintf("Set \"callbackHost\": %q in the oauth block, or add the redirect URI to the document.", host)
		}
	}
	for _, candidate := range listed {
		d, err := url.Parse(candidate)
		if err != nil || d.Scheme != s.Scheme || d.EscapedPath() != s.EscapedPath() || d.RawQuery != s.RawQuery {
			continue
		}
		if d.Port() != "" && d.Port() != s.Port() && strings.EqualFold(d.Hostname(), s.Hostname()) {
			return fmt.Sprintf("Set \"callbackPort\": %s in the oauth block, or add the redirect URI to the document.", d.Port())
		}
	}
	// A loopback URI is best listed without its port, which changes from one
	// login to the next unless callbackPort fixes it.
	suggest := sent
	if s.Scheme == "http" && isLoopbackName(strings.ToLower(s.Hostname())) {
		bare := *s
		bare.Host = s.Hostname()
		suggest = bare.String()
	}
	return fmt.Sprintf("Add %s to the document's redirect_uris.", suggest)
}

func isLoopbackName(host string) bool {
	return host == "127.0.0.1" || host == "::1" || host == "localhost"
}

// specialUsePrefixes are special-purpose ranges (RFC 6890 and its successors
// in the IANA registries) that netip's predicates do not cover.
var specialUsePrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
}

// isSpecialUseHost reports whether a URL host is localhost or a literal
// special-use address, which an authorization server does not fetch from in
// production (draft §10.7). Names are not resolved: the authorization server
// resolves them on its own network.
func isSpecialUseHost(host string) bool {
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	for _, prefix := range specialUsePrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// hostOf returns a URL's host without brackets or port, or "" when it cannot
// be parsed.
func hostOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
