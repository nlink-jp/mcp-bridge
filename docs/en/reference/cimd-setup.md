# Connecting with a Client ID Metadata Document

Some MCP servers register no clients and run no dynamic client registration.
They accept a **Client ID Metadata Document** instead: a JSON description of
the client, published at an `https` URL that is itself the `client_id`. The
authorization server fetches the document from that URL and checks the login
against it. Many such servers also admit only the document URLs their
administrators have allowed.

To connect mcp-bridge to one, you publish a document of your own — or your
organization does — and the server's administrators allow its URL.

**This route has not been run against a real server.** It was built from the
specifications (draft-ietf-oauth-client-id-metadata-document-03 and the MCP
authorization specification 2025-11-25) and from what one such server
publishes, and it is tested against a stand-in server. If your login fails,
[what to send](#if-it-does-not-work) is at the end.

## Is this the server for it?

The server's authorization server metadata says. Find it the way the login
does — the 401 from the server points at the server's metadata, which names the
authorization server — or ask the administrators. You need all three of:

- `"client_id_metadata_document_supported": true`
- `"authorization_response_iss_parameter_supported": true`
- `"none"` among `token_endpoint_auth_methods_supported`, or the field absent

Without the first two, mcp-bridge does not log in with a document (see
[why `iss` is required](#why-iss-is-required)). If the administrators have
instead registered your document's URL as an ordinary client, write it in
`clientId`, not `clientMetadataUrl`.

## 1. Publish a document

```json
{
  "client_id": "https://example.org/mcp-bridge/client-metadata.json",
  "client_name": "mcp-bridge (Example Corp)",
  "client_uri": "https://github.com/nlink-jp/mcp-bridge",
  "redirect_uris": ["http://127.0.0.1/callback", "http://localhost/callback"],
  "grant_types": ["authorization_code", "refresh_token"],
  "response_types": ["code"],
  "token_endpoint_auth_methods_supported": ["none"]
}
```

- **`client_id` is the document's own URL**, character for character. A
  trailing slash, a different case, or `http` for `https` is a different
  client.
- **`client_name`** is what the consent screen shows. Say who runs this bridge
  and what it is for.
- **`redirect_uris`** without a port match any port on the loopback address,
  which is what mcp-bridge uses by default (`http://127.0.0.1:<free port>/callback`).
  List `localhost` as well if you set `"callbackHost": "localhost"`. An `https`
  callback (`"callbackScheme": "https"`) must be listed exactly, with its port,
  and fixed with `callbackPort`.
- **No secret.** A document must not carry `client_secret`; the client is
  public and PKCE protects the code.
- Keep `refresh_token` in `grant_types`, or every expiry needs a new login.

Where you publish it matters as much as what is in it:

- **The URL must answer 200 itself.** The authorization server does not follow
  redirects. Moving the site to a custom domain later, so that the old URL
  redirects, breaks every login made with it.
- **Keep the URL for good.** A new URL is a new client to the authorization
  server, and every server that allowed the old one has to allow it again.
  Losing the domain would let someone else publish a document under it.
- **Keep it small** — authorization servers are advised to read no more than
  5 KB — and serve it as `application/json`.
- **Changing it may cost the grants.** An authorization server may drop
  existing consent when `redirect_uris` or other members change.
- **Protect who can change it.** Whoever can rewrite the document can change
  the redirect URIs every login is checked against.

## 2. Ask the administrators to allow it

Send them the URL and the `client_name`, and say plainly what allowing it
means:

- **mcp-bridge is a general bridge.** Allowing this document lets every
  stdio MCP client the user connects through mcp-bridge on their machine use
  the server's tokens — not one particular application.
- **It is a public client with a loopback redirect URI.** Like every such
  client, its identity rests on the document, not on a secret: anyone can name
  the same URL as their `client_id`. That is true of Claude Code's document as
  well.
- An organization that publishes its own document can say in `client_name`
  what the bridge is for, and decide for itself who may use it.

## 3. Configure

```json
{
  "servers": {
    "tracker": {
      "url": "https://tracker.example.com/api/v1/mcp",
      "oauth": {
        "clientMetadataUrl": "https://example.org/mcp-bridge/client-metadata.json",
        "scopes": ["access_as_user", "offline_access"]
      }
    }
  }
}
```

The endpoints are always discovered; `authorizeUrl`, `tokenUrl`, `clientId`
and `clientSecret` cannot be written beside `clientMetadataUrl`. Without
`scopes`, mcp-bridge requests what the server asks for, which may be every
scope it has; write `scopes` to request only what you use, and include
`offline_access` if the server needs it for a refresh token.

Update mcp-bridge before adding the key: older versions reject it as unknown.

## 4. Log in

```bash
mcp-bridge login tracker
```

Before the browser opens, the login prints what it found and checked:

```text
Discovering the authorization server...
Authorization server: https://tracker.example.com/api/oauth (named by https://tracker.example.com/.well-known/oauth-protected-resource/api/v1/mcp)
Client: https://example.org/mcp-bridge/client-metadata.json (Client ID Metadata Document)
Resource: https://tracker.example.com/api/v1/mcp
Scopes: access_as_user offline_access (from the configuration)
Client metadata document: https://example.org/mcp-bridge/client-metadata.json
  client_name: mcp-bridge (Example Corp)
  redirect URI http://127.0.0.1:53121/callback matches http://127.0.0.1/callback (loopback, any port)
Opening a browser to authorize tracker.
```

What the lines mean:

| Line | Meaning |
|---|---|
| `Client: … (Client ID Metadata Document)` | The document's URL is sent as the `client_id` |
| `Resource:` | Sent with the authorization request, the code exchange and every renewal |
| `matches … (loopback, any port)` | The document lists the loopback URI without a port |
| `matches … (localhost, any port; …)` | The same for `localhost`. Some authorization servers compare the port for `localhost`; if yours does, list the URI with its port and set `callbackPort` |
| `Warning: could not fetch the client metadata document …` | This machine could not reach the document. The login goes on, since the authorization server may reach it from its own network |
| `Warning: … a special-use address` | The document is on `localhost` or a private or loopback address, which authorization servers do not fetch outside development |
| `Warning: … advised to read no more than 5120` | The document is larger than authorization servers are advised to read |
| `Warning: … grant_types does not include refresh_token` | Every expiry will need a new login |

## Why it stops

The login stops before the browser opens in these cases, because the
authorization server would refuse the login on its own error page and never
return to mcp-bridge:

| Message | What to do |
|---|---|
| `does not publish client_id_metadata_document_supported` | The server does not take documents. If its administrators registered your URL as a client, write it in `clientId` |
| `names its issuer …` | The authorization server's metadata names another issuer than the one it was found for. Tell the server's operators |
| `does not publish authorization_response_iss_parameter_supported` | See [why `iss` is required](#why-iss-is-required) |
| `answers with a redirect` | Publish the document at the URL itself |
| `answers HTTP …` | The document is not served at that URL |
| `its client_id is …` | Make `client_id` the document's own URL exactly |
| `none of its redirect_uris matches …` | Follow the suggestion printed with it: set `callbackHost` or `callbackPort`, or add the URI to the document |
| `carries client_secret …`, `does not include none` | Remove the secret; the client is public |

After the browser, two more stops protect the code:

| Message | Meaning |
|---|---|
| `the authorization response came from …, not from …` | A different authorization server answered than the one this login asked. That can mean the request was forwarded; nothing was sent |
| `the authorization response carried no iss` | The authorization server published that it sends `iss` but did not; nothing was sent |

## Why `iss` is required

A document's URL is the same `client_id` at every authorization server. An
MCP server you add with the same `clientMetadataUrl` could name an
authorization server that passes the request on to a genuine one; the genuine
one shows its consent screen, and the code it returns would be sent to the
first one's token endpoint. The `iss` in the authorization response names the
authorization server that answered, so mcp-bridge sends the code only when it
is the one the login asked. An authorization server that does not publish
`iss` support cannot be told apart this way, and mcp-bridge does not log in to
it with a document.

## If it does not work

Open an issue with the output of `mcp-bridge login` (it holds no token), the
server's authorization server metadata, and your document. Leave out host
names you do not want to publish.
