# ADR-0010: Use a Client ID Metadata Document URL as the client

| Field | Value |
|-------|-------|
| Status | **Accepted** |
| Date | 2026-12-02 |
| Binds | mcp-bridge |
| Decision makers | nlink-jp maintainers |
| Triggered by | A user's design proposal (2026-12-02). An in-house MCP server supports only Client ID Metadata Documents, and its administrators restrict the accepted URLs to an allowlist; mcp-bridge cannot connect to it |
| Extends | [ADR-0001](0001-pre-registered-oauth-client.md) (scope), [ADR-0006](0006-discovery-with-a-pre-registered-client.md) (the configuration that discovers endpoints). Adds a note to the RFP's statements of scope (a pre-registered confidential client; DCR-capable providers are not the main target) |

## Context

A **Client ID Metadata Document (CIMD)** is a registration method in which a
client publishes a JSON description of itself at an `https` URL and uses that
URL itself as its `client_id` (draft-ietf-oauth-client-id-metadata-document,
-03 as of 2026-12). The authorization server fetches the document from the
`client_id` URL it receives and checks that the `redirect_uri` is listed in it.

The MCP specification 2025-11-25 makes CIMD the recommended registration method
and lowers dynamic client registration (RFC 7591) to MAY. A client that supports
all of them tries pre-registration → CIMD (when the authorization server
publishes `client_id_metadata_document_supported`) → dynamic registration →
asking the user, in that order. Clients MUST include `resource` (RFC 8707) in
both authorization requests and token requests.

**The reported case.** The in-house server whose public information the
proposer fetched (below, the target server) has an authorization server that
publishes `client_id_metadata_document_supported: true` and has no
`registration_endpoint`. Its only authentication method is `none`, PKCE is
`S256`, and it publishes `authorization_response_iss_parameter_supported: true`.
According to its user guide, only the CIMD URLs of Claude Code and Codex are
registered on the server. mcp-bridge has no legitimate way to connect to it.

- `"oauth": {}` tries dynamic registration and stops, as there is no
  registration endpoint.
- `"oauth": {"clientId": "<URL>"}` gets through mechanically (ADR-0006's
  configuration that discovers endpoints). But mcp-bridge has no document of
  its own. Writing Claude Code's URL means borrowing another client's identity.
  With a configuration that does not match the document (a redirect URI that is
  not listed, for instance), the authorization server does not send the user
  back to mcp-bridge (draft §6.1). mcp-bridge waits until the login's time limit
  (five minutes) and leaves no clue to the cause. Nor does it send `resource`.

**Relation to the scope.** The target of ADR-0001 and the RFP is a server that
does not support dynamic registration and requires a client registered with the
provider in advance. A server that restricts CIMD URLs to an allowlist has the
same shape; only the unit of registration has changed, from a `client_id` and
`client_secret` pair to a document URL. Draft §9.2 also says that enterprises
pre-registering the URLs of particular clients is "expected to be common". The
difference is that a CIMD client is a public client with no secret, which the
RFP's wording, "a pre-registered confidential client", does not cover.

**A risk particular to CIMD.** With pre-registration or dynamic registration,
the `client_id` differs from one authorization server to the next. With CIMD,
the same document URL is the same `client_id` at every authorization server.
This makes the following mix-up possible.

1. The user adds a malicious MCP server to the configuration with the same
   `clientMetadataUrl`.
2. The authorization endpoint of the authorization server that server's
   metadata names (the attacker's) forwards the request it receives unchanged
   to the genuine authorization server. The `client_id` is the same, so the
   genuine authorization server checks the document and shows its consent
   screen.
3. When the user consents, the genuine authorization server returns the
   authorization code to mcp-bridge's callback. The `state` matches.
4. mcp-bridge sends the authorization code and the PKCE verifier to the
   attacker's token endpoint. The attacker redeems them at the genuine
   authorization server and obtains tokens for the genuine server.

This is why draft -03 §7 requires a CIMD authorization server to include `iss`
(RFC 9207) in its authorization response. Checking `iss` also requires checking
that the `issuer` in the authorization server's metadata matches the identifier
by which that authorization server was named (RFC 8414 §3.3). Without that
check, the attacker's metadata could claim the genuine `issuer`.

Some things are unverified. Neither the proposer nor the maintainer has logged
in to the target server. Whether the target server allows mcp-bridge's document
is its operators' decision, and until they do, it cannot be tried against the
real server. What follows was decided from the specifications, the public
metadata the proposer fetched, and mcp-bridge's code.

## Decision

**Bring servers that restrict CIMD URLs to an allowlist into scope as a form of
pre-registration.** It also works with open CIMD servers that accept any URL,
but those are not the main target (Claude Code and others handle them
themselves).

**Add `clientMetadataUrl` to the `oauth` block.** Its value is the URL of a
CIMD document, sent as the `client_id`. Using CIMD is stated explicitly with
this key. A `clientId` that starts with `https://` is not taken as a sign of
CIMD (draft §9.1). On load, the following are checked.

- The URL conditions of draft §3: `https`, a host, a path that is neither empty
  nor `/`, and no userinfo, fragment, or `.` or `..` segments. A query is
  SHOULD NOT, so it is not refused.
- It cannot be written together with `clientId`, `clientSecret`,
  `authorizeUrl` or `tokenUrl`.
- `clientAuthMethod` is either absent or `"none"`.
- `extraParams` cannot hold `resource` (mcp-bridge sets it).

**The endpoints are always discovered.** That is why `authorizeUrl` and
`tokenUrl` cannot be written. The safety of this configuration rests on three
things discovery checks and on the `resource` discovery settles. There is no
way to know that an authorization server which publishes no metadata supports
CIMD. If its administrators have registered the URL, writing it in `clientId`
remains open (the pattern of draft §9.2).

**Discovery checks the following three, and stops before opening a browser if
any is missing.** No dynamic registration is attempted.

1. The authorization server's metadata has
   `client_id_metadata_document_supported: true`.
2. The metadata's `issuer` matches, as a string, the identifier by which that
   authorization server was named (the value in the MCP server's metadata's
   `authorization_servers`; when it was not found there but on the MCP server's
   host, that origin).
3. The metadata has `authorization_response_iss_parameter_supported: true`.

**Before opening a browser, mcp-bridge fetches and checks the document
itself.** It fetches under the same conditions as the authorization server (no
redirects followed, anything but 200 is a failure). The content must have a
`client_id` that matches the configured URL, a `client_name` and
`redirect_uris`, a listed URI that the redirect URI about to be sent matches,
no secrets, and an authentication method consistent with `none` (details in the
design memo).

- Content that does not match, a non-200 answer, or a redirect: stop. The
  authorization server would fail as well.
- A failure of the communication itself (name resolution, connection, TLS):
  warn and continue. The authorization server may still reach it.
- A document URL whose host is a special-use IP address (RFC 6890) or
  `localhost`: warn and continue. The authorization server does not fetch from
  there in production (draft §10.7), but an exception is allowed for
  development, so this does not stop.

**A redirect URI matches when it is identical, or when it is a loopback URI
that differs only in the port.** That is the case when the document's URI is
`127.0.0.1`, `[::1]` or `localhost`, the scheme, host and path match, and the
document's URI has no port (RFC 8252 §7.3, RFC 9700 §4.1.3, draft §4.2). Which
rule matched is shown. The RFCs free the port for IP literals, so a match on
`localhost` adds that some authorization servers compare the port there.

**Check the authorization response's `iss`.** If the callback has no `iss`, or
it does not match the metadata's `issuer`, stop without sending the
authorization code to the token endpoint. When an error response (`error`) has
no `iss`, there is no authorization code to protect, so the authorization
server's error is reported as it is.

**Send `resource` in three places: the authorization request, the code
exchange, and renewal.** Its value is the `resource` in the MCP server's
metadata, or the configured `url` when that metadata was not obtained. It is
stored in the discovery result (`discovery.json`), and `run`'s renewal reads it
from there. Other configurations do not send it (ADR-0006's decision stands).

**Show what discovery decided and what the checks found, with their sources**
(as in ADR-0006). Strings read from the document have control characters
removed just before they are shown.

## Consequences

- **This is released without having been tried against the target server.**
  Both READMEs keep that distinction. The check will be made in the proposer's
  environment once the target server's administrators allow the proposer's
  document.
- mcp-bridge versions before this one reject `clientMetadataUrl` as an unknown
  key (ADR-0004). Upgrade first, change the configuration second.
- The behaviour of `"oauth": {}`, `clientId` configurations and `tokenCommand`
  does not change.
- **A CIMD authorization server that does not send `iss` cannot be connected
  to.** Implementations following an early revision of the draft (-00, which
  the MCP specification cites) may be like that. If one is observed, this
  decision is revisited.
- **A configuration that borrows another client's URL cannot be prevented.**
  The document check passes for Claude Code's document too. But borrowing is
  already possible with today's `clientId`, so it is not a risk this change
  adds. The README and the guide tell users to use a document they or their
  organization control. Refusing known URLs is not done: the list cannot be
  maintained and is easy to get around.
- **Allowing mcp-bridge's document lets every stdio client the user connects to
  mcp-bridge on their machine use the tokens.** The guide states this as it is,
  so that the administrators who allow it can decide.
- The document check sends a GET from the user's machine to the document URL at
  every login. Whoever operates the document's host learns the user's IP
  address and the time of the login. The README says so in a sentence.
- `discovery.json` gains `resource`, and for CIMD configurations `client_id`
  holds the document URL. When `run` reads, for a CIMD configuration, a
  discovery result whose `client_id` differs from the configuration or that has
  no `resource`, it asks for a new login. `inspect` shows this as "not logged
  in", as it does when there is no discovery result.

## Alternatives considered

**Have users write another client's (Claude Code's, say) URL in `clientId`.**
Rejected. It borrows another client's identity, and undermines both what the
consent screen shows and what the administrators' allowance means.

**Treat a `clientId` that starts with `https://` as CIMD.** Rejected. Draft
§9.1 says this is not a reliable signal. Users with pre-registered IDs that
start with `https://` would break.

**Use CIMD automatically with `"oauth": {}` when the authorization server
supports it.** Deferred. There is no document to use (whether to publish an
official one is undecided). With an authorization server that supports both
CIMD and dynamic registration and restricts CIMD URLs to an allowlist, choosing
CIMD fails at once, and since the failure happens on the authorization server's
page, mcp-bridge cannot fall back to dynamic registration. The identity would
also change silently. It also goes against ADR-0001's "do not guess".

**Allow `clientMetadataUrl` in configurations that write `authorizeUrl` and
`tokenUrl`.** Rejected. There would be no way to check support for CIMD,
the `issuer`, or support for `iss`, and no discovery result to settle
`resource`.

**Check `iss` only when the authorization server publishes support (the
minimum of RFC 9207).** Rejected. It would not prevent the mix-up with
authorization servers that do not publish it. The risk arises only in the CIMD
configuration, so support is required in that configuration.

**Have mcp-bridge serve the document locally (publish it on loopback).**
Rejected. An authorization server must not fetch documents at special-use
addresses (RFC 6890) (draft §10.7).

**Do not check the document beforehand.** Rejected. The failure would happen on
the authorization server's page, and mcp-bridge would only wait until its time
limit.

**Stop also when the document cannot be fetched.** Rejected. It would refuse,
for no reason, a setup where mcp-bridge cannot fetch the document but the
authorization server can (the document is on another network).

**Send `resource` in every OAuth configuration.** Rejected. It overturns
ADR-0006's decision (Entra ID). It is a separate question from this ADR.

**Check the `issuer` match and `iss` in every configuration that discovers.**
Rejected. The `issuer` of Entra ID's common endpoint contains `{tenantid}` and
does not match (ADR-0006). The mix-up risk arises with CIMD, where the
`client_id` is shared between authorization servers.

**Support key-based authentication (`private_key_jwt`).** Out of scope. A stdio
bridge running on the user's machine has nowhere to keep a key safely.
`software_statement` (draft §4.3), PAR and DPoP are out of scope as well. The
target server publishes PAR and DPoP, but does not require them.

**Have nlink-jp publish an official document for mcp-bridge.** On hold.
Publishing one brings the responsibility to keep the URL permanently (draft
§10.4) and to protect the right to rewrite it. This ADR's implementation works
with documents users or organizations publish themselves, so it stands without
an official one. If one is published, a location with no redirects (the
organization's website) is the candidate, to be decided separately.

## References

- A user's design proposal, "Make OAuth Client ID Metadata Documents (CIMD)
  usable in mcp-bridge" (2026-12-02). It contains no code or PoC. Its P1 and P2
  were adopted, P3 put on hold and P4 deferred. The protection against mix-up
  (`issuer` and `iss`), forbidding the configuration that writes endpoints, and
  stopping on HTTP failures were added in the maintainer's review
- [draft-ietf-oauth-client-id-metadata-document-03](https://datatracker.ietf.org/doc/draft-ietf-oauth-client-id-metadata-document/)
  — §3 (URL), §4 (document; §4.1 no secrets, §4.2 redirect URI), §5
  (authentication method), §6 (fetching, and §6.1 on failure), §7 (`iss`),
  §9.1, §9.2, §10.4, §10.5, §10.7, §10.11
- [MCP Authorization (2025-11-25)](https://modelcontextprotocol.io/specification/2025-11-25/basic/authorization)
  — Client Registration Approaches, Client ID Metadata Documents, Resource
  Parameter Implementation, Localhost Redirect URI Risks
- RFC 8414 §3.3 — validating the metadata's `issuer`
- RFC 9207 — `iss` in the authorization response
- RFC 8707 — Resource Indicators
- RFC 8252 §7.3, RFC 9700 §4.1.3 — loopback redirect URIs and ports
- [ADR-0001](0001-pre-registered-oauth-client.md),
  [ADR-0004](0004-single-file-strict-json-config.md),
  [ADR-0006](0006-discovery-with-a-pre-registered-client.md)
- Design details: [v0.5.0 design memo](../history/v0.5.0-design.md)
