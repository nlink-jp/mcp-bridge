# ADR-0010: Client ID Metadata Document の URL をクライアントとして使う

| Field | Value |
|-------|-------|
| Status | **Accepted** |
| Date | 2026-12-02 |
| Binds | mcp-bridge |
| Decision makers | nlink-jp maintainers |
| Triggered by | 利用者からの設計提案（2026-12-02）。Client ID Metadata Document だけに対応し、受け付ける URL を管理者が許可リストで絞る社内の MCP サーバに、mcp-bridge で接続できない |
| Extends | [ADR-0001](0001-pre-registered-oauth-client.ja.md)（守備範囲）、[ADR-0006](0006-discovery-with-a-pre-registered-client.ja.md)（エンドポイントを探す構成）。RFP の守備範囲の記述（事前登録の confidential client、DCR 対応プロバイダは主対象外）に注記を加える |

## Context

**Client ID Metadata Document（以下 CIMD）** は、クライアントが自分の情報を書いた JSON を
`https` の URL で公開し、その URL をそのまま `client_id` として使う登録方式である
（draft-ietf-oauth-client-id-metadata-document、2026-12 時点で -03）。認可サーバは、送られてきた
`client_id` の URL から文書を取得し、`redirect_uri` が文書に載っているかを確かめる。

MCP 仕様 2025-11-25 は、CIMD を登録方式の推奨に置き、動的登録（RFC 7591）を「してもよい」に下げた。
全部に対応するクライアントは、事前登録 → CIMD（認可サーバが `client_id_metadata_document_supported`
を公開しているとき）→ 動的登録 → 利用者に入力してもらう、の順に試す。クライアントは認可要求と
トークン要求の両方に `resource`（RFC 8707）を付けなければならない。

**報告された事例。** 提案者が公開情報を取得した社内サーバ（以下、対象サーバ）の認可サーバは、
`client_id_metadata_document_supported: true` を公開し、`registration_endpoint` を持たない。
認証方式は `none` だけ、PKCE は `S256`、`authorization_response_iss_parameter_supported: true`。
利用者向けガイドによると、サーバ側には Claude Code と Codex の CIMD 文書の URL だけを登録している。
mcp-bridge には、この相手に接続する正当な手段が無い。

- `"oauth": {}` は動的登録を試み、登録口が無いので止まる。
- `"oauth": {"clientId": "<URL>"}` は、仕組みの上では通る（ADR-0006 の、エンドポイントを探す構成）。
  しかし mcp-bridge は自分の文書を持たない。Claude Code の URL を書けば、他のクライアントの身元を
  借りることになる。文書と合わない設定（redirect URI が載っていないなど）では、認可サーバは利用者を
  mcp-bridge に戻さない（ドラフト §6.1）。mcp-bridge はログインの待ち時間の上限（5 分）まで待ち、
  原因の手がかりを残さない。`resource` も送らない。

**守備範囲との関係。** ADR-0001 と RFP の対象は、動的登録に対応せず、プロバイダに事前登録した
クライアントを要求するサーバである。CIMD の URL を許可リストで絞るサーバはこれと同じ構図で、
登録の単位が「`client_id` と `client_secret` の組」から「文書の URL」に変わっただけである。
違いは、CIMD のクライアントが秘密を持たない公開クライアントであることで、RFP の「事前登録の
confidential client」という書き方には収まらない。ドラフト §9.2 も、
企業が特定のクライアントの URL を事前登録する形を「一般的になると見込まれる」としている。

**CIMD に固有の危険。** 事前登録や動的登録では、`client_id` は認可サーバごとに違う。CIMD では、
同じ文書の URL がどの認可サーバに対しても同じ `client_id` になる。このため、次の取り違え
（mix-up）が成り立つ。

1. 利用者が、悪意のある MCP サーバを、同じ `clientMetadataUrl` で設定に加える。
2. そのサーバのメタデータが指す認可サーバ（攻撃者のもの）の認可エンドポイントは、受け取った要求を
   そのまま本物の認可サーバへ転送する。`client_id` が同じなので、本物の認可サーバは文書を確かめて
   同意画面を出す。
3. 利用者が同意すると、本物の認可サーバは認可コードを mcp-bridge のコールバックへ返す。`state` は一致する。
4. mcp-bridge は、認可コードと PKCE の検証値を、攻撃者のトークンエンドポイントへ送る。攻撃者は
   それを本物の認可サーバで引き換え、本物のサーバのトークンを得る。

ドラフト -03 §7 が、CIMD の認可サーバに認可応答の `iss`（RFC 9207）を付けることを求めているのは
このためである。`iss` を確かめるには、認可サーバのメタデータの `issuer` が、その認可サーバとして
名指された識別子と一致していること（RFC 8414 §3.3）も確かめる必要がある。確かめなければ、攻撃者の
メタデータが本物の `issuer` を名乗れる。

確かめられていないことがある。対象サーバへのログインは、提案者も保守者も行っていない。対象サーバが
mcp-bridge の文書を許可するかどうかは先方の判断であり、許可されるまで実機では確かめられない。
以下は、仕様、提案者が取得した公開メタデータ、mcp-bridge のコードから決めたものである。

## Decision

**CIMD の URL を許可リストで絞るサーバを、事前登録の一種として守備範囲に入れる。** どの URL でも
受け付ける開かれた CIMD サーバにも使えるが、主な対象ではない（Claude Code などが自分で扱える）。

**`oauth` ブロックに `clientMetadataUrl` を加える。** 値は CIMD 文書の URL で、`client_id` として送る。
CIMD を使うことは、このキーで明示する。`clientId` が `https://` で始まることを CIMD の印とはしない
（ドラフト §9.1）。読み込むときに次を確かめる。

- ドラフト §3 の URL の条件: `https`、ホストがある、パスが空でも `/` でもない、ユーザー情報部分・
  フラグメント・`.` や `..` のセグメントを含まない。クエリは SHOULD NOT なので拒否しない。
- `clientId`、`clientSecret`、`authorizeUrl`、`tokenUrl` とは同時に書けない。
- `clientAuthMethod` は書かないか `"none"` だけ。
- `extraParams` に `resource` を書けない（mcp-bridge が付ける）。

**エンドポイントは必ず探す。** `authorizeUrl` と `tokenUrl` を書けないのはこのためである。この構成の
安全は、探索で確かめる 3 つの事柄と、探索で決まる `resource` に依っている。メタデータを公開しない
認可サーバが CIMD に対応していると知る手段は無い。管理者がその URL を登録済みなら、`clientId` に書く
道が残る（ドラフト §9.2 の形）。

**探索では、次の 3 つを確かめ、どれかが欠ければブラウザを開く前に止まる。** 動的登録は行わない。

1. 認可サーバのメタデータに `client_id_metadata_document_supported: true` がある。
2. メタデータの `issuer` が、その認可サーバとして名指された識別子（MCP サーバのメタデータの
   `authorization_servers` の値、そこで見つからず MCP サーバのホストで見つけた場合はそのオリジン）と、
   文字列として一致する。
3. メタデータに `authorization_response_iss_parameter_supported: true` がある。

**ブラウザを開く前に、mcp-bridge 自身が文書を取得して確かめる。** 認可サーバと同じ条件で取得する
（リダイレクトに従わない、200 以外は失敗）。中身の条件は、`client_id` が設定の URL と一致する、
`client_name` と `redirect_uris` がある、これから送る redirect URI が文書のどれかに合う、秘密情報を
載せていない、認証方式が `none` と矛盾しない、である（細目は設計メモ）。

- 中身が合わない、200 以外が返る、リダイレクトが返る: 止まる。認可サーバでも必ず失敗する。
- 通信そのものが失敗する（名前解決、接続、TLS）: 警告して続ける。認可サーバからは取れるかもしれない。
- 文書の URL のホストが特殊用途の IP アドレス（RFC 6890）か `localhost` である: 警告して続ける。
  認可サーバは本番ではそこを取りに行かない（ドラフト §10.7）が、開発用の例外が認められているので止めない。

**redirect URI は、完全一致か、loopback でポートだけが違う場合に合うとみなす。** 文書の URI が
`127.0.0.1`・`[::1]`・`localhost` で、スキームとホストとパスが一致し、文書の側にポートが無い場合で
ある（RFC 8252 §7.3、RFC 9700 §4.1.3、ドラフト §4.2）。どの規則で合ったかを表示する。RFC がポートを
自由にしているのは IP リテラルなので、`localhost` で合った場合は、認可サーバによってはポートを照合する
ことを添える。

**認可応答の `iss` を確かめる。** コールバックに `iss` が無い、またはメタデータの `issuer` と一致しない
場合、認可コードをトークンエンドポイントへ送らずに止まる。エラー応答（`error`）に `iss` が無い場合は、
守るべき認可コードが無いので、認可サーバのエラーをそのまま報告する。

**`resource` を、認可要求、コード交換、更新の 3 か所に付ける。** 値は MCP サーバのメタデータの
`resource`、メタデータが得られなかった場合は設定の `url` である。
探索の結果（`discovery.json`）に保存し、`run` の更新はそこから読む。CIMD 以外の構成には付けない
（ADR-0006 の判断は変えない）。

**探して決めたこと、確かめた結果を、出所とともに表示する**（ADR-0006 と同じ）。文書から読んだ文字列は、
表示の直前に制御文字を取り除く。

## Consequences

- **対象サーバに対しては実機未検証のままリリースする。** 両 README にその区別を残す。確認は、対象サーバの
  管理者が提案者の文書を許可したあと、提案者の環境で行う。
- この版より古い mcp-bridge は `clientMetadataUrl` を未知のキーとして拒否する（ADR-0004）。
  更新が先で、設定の変更が後である。
- `"oauth": {}`、`clientId` の構成、`tokenCommand` の振る舞いは変わらない。
- **`iss` を付けない CIMD の認可サーバには接続できない。** ドラフトの初期の版（MCP 仕様が参照する -00）
  に沿った実装がそうである可能性がある。観測したら、この判断を見直す。
- **他のクライアントの URL を借りる設定は防げない。** 文書の確認は、Claude Code の文書でも合格する。
  ただし、借りることは今の `clientId` でもできるので、この変更が新しく足す危険ではない。README とガイドでは、
  自分か組織が管理する文書を使うよう案内する。既知の URL の拒否は、一覧を保守しきれず迂回も容易なので行わない。
- **mcp-bridge の文書を許可することは、利用者がその手元で mcp-bridge につないだあらゆる stdio クライアントに
  トークンを使わせることである。** 許可する管理者が判断できるよう、ガイドにそのまま書く。
- 文書の確認は、ログインのたびに利用者の機械から文書の URL へ GET を送る。文書の置き場所の運営者に、
  利用者の IP アドレスとログインの時刻が分かる。README に一文書く。
- `discovery.json` に `resource` が加わり、CIMD の構成では `client_id` にも文書の URL が入る。
  CIMD の構成で、`client_id` が設定と違うか `resource` の無い探索結果を読んだ `run` は、ログインの
  やり直しを案内する。`inspect` はこれを、探索結果が無い場合と同じく「not logged in」と表示する。

## Alternatives considered

**`clientId` に他のクライアント（Claude Code など）の URL を書いてもらう。** 却下。他のクライアントの
身元を借りることになり、同意画面の表示と管理者の許可の意味を、どちらも損なう。

**`clientId` が `https://` で始まれば CIMD とみなす。** 却下。ドラフト §9.1 は、これを確かな印ではない
としている。`https://` で始まる事前登録の ID を使っている利用者が壊れる。

**`"oauth": {}` で、認可サーバが CIMD に対応していれば自動で使う。** 見送り。使う文書が無い（公式の文書を
出すかは未決）。CIMD と動的登録の両方に対応し、CIMD の URL を許可リストで絞る認可サーバでは、CIMD を
選んだ途端に失敗し、失敗は認可サーバの画面で起きるので動的登録へ切り替えられない。身元も黙って変わる。
ADR-0001 の「推測しない」にも反する。

**`authorizeUrl` と `tokenUrl` を書く構成でも `clientMetadataUrl` を許す。** 却下。CIMD への対応、
`issuer`、`iss` への対応を確かめる手段が無く、`resource` を決める探索結果も無い。

**`iss` を、認可サーバが対応を公開しているときだけ確かめる（RFC 9207 の最低限）。** 却下。公開して
いない認可サーバに対しては取り違えを防げない。CIMD の構成でだけ起きる危険なので、この構成では
対応を必須にする。

**文書を mcp-bridge が手元で配る（loopback で公開する）。** 却下。認可サーバは特殊用途のアドレス
（RFC 6890）の文書を取りに行ってはならない（ドラフト §10.7）。

**文書を事前に確かめない。** 却下。失敗が認可サーバの画面で起き、mcp-bridge は待ち時間の上限まで待つだけになる。

**文書を取りに行けないときも止める。** 却下。mcp-bridge からは取れないが認可サーバからは取れる構成
（文書が別の網にある）を、理由なく拒むことになる。

**`resource` をすべての OAuth 構成で付ける。** 却下。ADR-0006 の判断（Entra ID）を覆す。この ADR とは別の問題である。

**`issuer` の一致と `iss` の確認を、すべての探索する構成で行う。** 却下。Entra ID の共通エンドポイントの
`issuer` は `{tenantid}` を含み、一致しない（ADR-0006）。取り違えの危険は、`client_id` が認可サーバの間で
共通になる CIMD で生じる。

**鍵による認証（`private_key_jwt`）に対応する。** 範囲外。手元で動く stdio ブリッジには、鍵を安全に
保管する場所が無い。`software_statement`（ドラフト §4.3）、PAR、DPoP も範囲外とする。対象サーバは
PAR と DPoP を公開しているが、必須ではない。

**nlink-jp が mcp-bridge の公式の文書を公開する。** 保留。公開すると、URL を恒久的に維持する責任
（ドラフト §10.4）と、書き換えの権限を守る責任が生じる。この ADR の実装は利用者や組織が公開した文書で
動くので、公式の文書が無くても成り立つ。公開する場合は、リダイレクトの生じない置き場所（組織の公式サイト）
を候補とし、改めて決める。

## References

- 利用者からの設計提案「mcp-bridge で OAuth Client ID Metadata Document（CIMD）を使えるようにする」
  （2026-12-02）。コード・PoC は含まない。提案の P1・P2 を採り、P3 を保留、P4 を見送った。取り違えへの
  備え（`issuer` と `iss`）、エンドポイントを書く構成の禁止、HTTP の失敗を止める扱いは、保守者の検討で加えた
- [draft-ietf-oauth-client-id-metadata-document-03](https://datatracker.ietf.org/doc/draft-ietf-oauth-client-id-metadata-document/)
  — §3（URL）、§4（文書、§4.1 秘密を載せない、§4.2 redirect URI）、§5（認証方式）、§6（取得と §6.1 失敗時）、
  §7（`iss`）、§9.1・§9.2、§10.4・§10.5・§10.7・§10.11
- [MCP Authorization (2025-11-25)](https://modelcontextprotocol.io/specification/2025-11-25/basic/authorization)
  — Client Registration Approaches、Client ID Metadata Documents、Resource Parameter Implementation、
  Localhost Redirect URI Risks
- RFC 8414 §3.3 — メタデータの `issuer` の検証
- RFC 9207 — 認可応答の `iss`
- RFC 8707 — Resource Indicators
- RFC 8252 §7.3、RFC 9700 §4.1.3 — loopback の redirect URI とポート
- [ADR-0001](0001-pre-registered-oauth-client.ja.md)、[ADR-0004](0004-single-file-strict-json-config.ja.md)、
  [ADR-0006](0006-discovery-with-a-pre-registered-client.ja.md)
- 設計の詳細: [v0.5.0 設計メモ](../history/v0.5.0-design.ja.md)
