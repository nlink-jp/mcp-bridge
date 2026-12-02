# Client ID Metadata Document での接続

クライアントを登録せず、動的登録も行わない MCP サーバがあります。そうしたサーバは代わりに
**Client ID Metadata Document** を受け付けます。クライアントの情報を書いた JSON を `https` の URL で
公開し、その URL をそのまま `client_id` とするものです。認可サーバはその URL から文書を取得し、
ログインを文書と照らし合わせます。多くの場合、管理者が許可した文書の URL しか通しません。

mcp-bridge で接続するには、自分か組織で文書を公開し、その URL をサーバの管理者に許可してもらいます。

**この経路は、実サーバでは動かしていません。** 仕様（draft-ietf-oauth-client-id-metadata-document-03
と MCP の認可仕様 2025-11-25）と、そうしたサーバの 1 つが公開している情報から作り、試験用の模擬サーバで
確かめています。ログインがうまくいかないときは、[送ってほしいもの](#うまくいかないとき)を最後に書いています。

## 対象のサーバか確かめる

認可サーバのメタデータで分かります。ログインと同じ道筋（サーバの 401 応答がサーバのメタデータを示し、
そこに認可サーバが書かれている）でたどるか、管理者に尋ねてください。次の 3 つがすべて要ります。

- `"client_id_metadata_document_supported": true`
- `"authorization_response_iss_parameter_supported": true`
- `token_endpoint_auth_methods_supported` に `"none"` がある（この項目が無くてもよい）

最初の 2 つが無いと、mcp-bridge は文書でのログインを行いません（[`iss` が必須の理由](#iss-が必須の理由)）。
管理者が文書の URL を通常のクライアントとして登録している場合は、`clientMetadataUrl` ではなく
`clientId` に書きます。

## 1. 文書を公開する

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

- **`client_id` は文書自身の URL** と 1 文字も違わないこと。末尾のスラッシュ、大文字小文字、
  `https` と `http` の違いは、別のクライアントになります。
- **`client_name`** は同意画面に出る名前です。誰が何のために動かすブリッジかを書きます。
- **`redirect_uris`** は、ポートを書かなければ loopback のどのポートにも合います。mcp-bridge の既定
  （`http://127.0.0.1:<空いているポート>/callback`）はこれで足ります。`"callbackHost": "localhost"` に
  するなら `localhost` も載せます。`https` のコールバック（`"callbackScheme": "https"`）は、ポートまで
  含めてそのまま載せ、`callbackPort` で固定します。
- **秘密は載せません。** 文書に `client_secret` を書いてはいけません。公開クライアントで、認可コードは
  PKCE が守ります。
- `grant_types` には `refresh_token` を残します。無いと、期限が切れるたびにログインし直すことになります。

中身と同じくらい、置き場所が大事です。

- **その URL 自体が 200 を返すこと。** 認可サーバはリダイレクトに従いません。あとでサイトを独自ドメインへ
  移し、古い URL がリダイレクトするようになると、その URL でのログインはすべて壊れます。
- **URL を変えないこと。** 新しい URL は、認可サーバにとって新しいクライアントです。古い URL を許可した
  サーバすべてで、許可し直しが要ります。ドメインを失うと、他人がその下に文書を置けます。
- **小さく保つこと。** 認可サーバは 5 KB を超えて読まないよう勧められています。`application/json` で
  配ってください。
- **変えると同意が失われることがあります。** 認可サーバは、`redirect_uris` などが変わったときに、
  それまでの同意を取り消すことがあります。
- **書き換えられる人を限ること。** 文書を書き換えられる人は、すべてのログインが照らされる redirect URI を
  変えられます。

## 2. 管理者に許可を依頼する

URL と `client_name` を伝え、許可が何を意味するかをはっきり書きます。

- **mcp-bridge は汎用のブリッジです。** この文書を許可すると、利用者がその手元で mcp-bridge につないだ
  あらゆる stdio の MCP クライアントが、そのサーバのトークンを使えるようになります。特定の
  アプリケーション 1 つではありません。
- **loopback の redirect URI を使う公開クライアントです。** この種のクライアントはどれも、身元を秘密では
  なく文書に頼っています。同じ URL を `client_id` に書くことは誰にでもできます。Claude Code の文書も
  同じです。
- 組織が自分で文書を公開すれば、`client_name` にブリッジの用途を書き、誰に使わせるかを組織の側で決められます。

## 3. 設定する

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

エンドポイントは必ず探します。`clientMetadataUrl` と並べて `authorizeUrl`・`tokenUrl`・`clientId`・
`clientSecret` は書けません。`scopes` を書かないと、サーバが求めるもの（サーバの持つスコープ全部の
こともあります）を要求します。使う操作の分だけにするなら `scopes` を書き、refresh token に要るなら
`offline_access` も書きます。

このキーを追加する前に mcp-bridge を更新してください。古い版は未知のキーとして拒否します。

## 4. ログインする

```bash
mcp-bridge login tracker
```

ブラウザを開く前に、見つけたことと確かめたことを表示します。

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

各行の意味:

| 行 | 意味 |
|---|---|
| `Client: … (Client ID Metadata Document)` | 文書の URL を `client_id` として送る |
| `Resource:` | 認可要求、コード交換、毎回の更新に付ける |
| `matches … (loopback, any port)` | 文書が loopback の URI をポートなしで載せている |
| `matches … (localhost, any port; …)` | `localhost` で同じ。認可サーバによっては `localhost` のときポートを照合する。その場合はポートつきで載せ、`callbackPort` を書く |
| `Warning: could not fetch the client metadata document …` | この機械から文書に届かなかった。認可サーバは自分の網から届くかもしれないので続ける |
| `Warning: … a special-use address` | 文書が `localhost` か、プライベート・loopback のアドレスにある。認可サーバは開発用途の外ではそこを取りに行かない |
| `Warning: … advised to read no more than 5120` | 文書が、認可サーバが読むよう勧められている大きさを超えている |
| `Warning: … grant_types does not include refresh_token` | 期限が切れるたびにログインし直すことになる |

## 止まる場合

次の場合、ブラウザを開く前に止まります。認可サーバは自分のエラー画面で拒否し、mcp-bridge には
戻らないからです。

| 表示 | 対処 |
|---|---|
| `does not publish client_id_metadata_document_supported` | サーバが文書を受け付けない。管理者が URL をクライアントとして登録しているなら `clientId` に書く |
| `names its issuer …` | 認可サーバのメタデータが、見つけたときの識別子と違う issuer を名乗っている。サーバの運営者に伝える |
| `does not publish authorization_response_iss_parameter_supported` | [`iss` が必須の理由](#iss-が必須の理由)を参照 |
| `answers with a redirect` | その URL 自体に文書を置く |
| `answers HTTP …` | その URL で文書が配られていない |
| `its client_id is …` | `client_id` を文書自身の URL に正確に合わせる |
| `none of its redirect_uris matches …` | 一緒に出る案内に従う（`callbackHost` か `callbackPort` を書く、または文書に URI を加える） |
| `carries client_secret …`、`does not include none` | 秘密を取り除く。公開クライアントである |

ブラウザのあとにも、認可コードを守るために止まる場合が 2 つあります。

| 表示 | 意味 |
|---|---|
| `the authorization response came from …, not from …` | このログインが求めたのと違う認可サーバが応答した。要求が転送された可能性がある。何も送っていない |
| `the authorization response carried no iss` | 認可サーバは `iss` を送ると公開しているのに、送らなかった。何も送っていない |

## `iss` が必須の理由

文書の URL は、どの認可サーバに対しても同じ `client_id` になります。同じ `clientMetadataUrl` で加えた
MCP サーバが、要求を本物の認可サーバへ受け渡す認可サーバを示すことができます。本物の認可サーバは同意画面を
出し、返した認可コードは、最初の認可サーバのトークンエンドポイントへ送られてしまいます。認可応答の `iss` は
応答した認可サーバを示すので、mcp-bridge は、それがこのログインの求めた認可サーバのときだけコードを送ります。
`iss` への対応を公開していない認可サーバは、この方法で見分けられないので、文書でのログインを行いません。

## うまくいかないとき

`mcp-bridge login` の出力（トークンは含みません）、サーバの認可サーバのメタデータ、文書を添えて issue を
開いてください。公開したくないホスト名は伏せてください。
