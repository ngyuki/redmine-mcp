# redmine-mcp

Redmine REST API を呼び出す MCP サーバーです。

> [!NOTE]
> これは、systemd を使って MCP サーバーのトークン（API キー）をエージェントから安全に隔離できるかを試すための、実験用の実装です。
> MCP サーバーとしての機能は最小限にしています。

普通の stdio MCP サーバーとしても、systemd の Socket Activation 経由でも動かせます。

## ツール

メソッドごとに `redmine_get`、`redmine_post`、`redmine_put`、`redmine_delete` の 4 つのツールがあります。

| 引数 | 説明 |
|---|---|
| `path` | `/issues/123.json` のようなパス、または Redmine ホスト上の完全 URL |
| `query` | クエリパラメータ（例: `{"status_id":"open","assigned_to_id":"me"}`） |
| `body` | `redmine_post` と `redmine_put` だけ。JSON のリクエストボディ（例: `{"issue":{"notes":"コメント"}}`） |

- Redmine 以外のホストの URL は拒否します。
- リダイレクトは追いません（API キーのヘッダーが別ホストに送られるのを防ぐため）。
- レスポンスは 1MB で切り詰めます。

## 設定

| 環境変数 | 説明 |
|---|---|
| `REDMINE_BASEURL` | Redmine の URL（必須。例: `https://redmine.example.com`） |
| `REDMINE_APIKEY` | API キー |
| `REDMINE_APIKEY_FILE` | API キーを書いたファイルのパス。`REDMINE_APIKEY` とどちらか一方を指定する（両方指定するとエラー） |

## セットアップ（stdio MCP サーバーとして使う）

ビルドします。

```bash
make build
```

`go install` でもインストールできます。

```bash
go install github.com/ngyuki/redmine-mcp@latest
```

Claude Code の MCP 設定に、ビルドした `redmine-mcp` を stdio サーバーとして登録します。

```json
{
  "mcpServers": {
    "redmine": {
      "type": "stdio",
      "command": "/path/to/redmine-mcp",
      "env": {
        "REDMINE_BASEURL": "https://redmine.example.com",
        "REDMINE_APIKEY_FILE": "/path/to/apikey"
      }
    }
  }
}
```

MCP サーバーは Claude Code の環境変数を引き継ぎます。そのため、`REDMINE_BASEURL` と `REDMINE_APIKEY` を設定したシェルから Claude Code を起動するだけでも動きます。その場で一時的に試すなら次のようにします。

```bash
claude --strict-mcp-config --mcp-config '{"mcpServers":{"redmine":{"command":"./redmine-mcp"}}}'
```

この方法では、MCP サーバーはエージェントと同じユーザー、同じ環境で動きます。エージェントは API キー（設定ファイル、環境変数、キーのファイル）をそのまま読めます。

## systemd を使ってトークンを隔離する

### 背景

fence などのサンドボックスで Claude Code を動かし、`pass`、GPG、秘密情報のディレクトリをエージェントから隠したいとします。stdio の MCP サーバーは Claude Code の子プロセスとして起動するので、一緒にサンドボックスに入ります。その結果、トークンを読めなくなって MCP サーバーも動かなくなります。

そこで、MCP サーバーだけをサンドボックスの外で systemd に起動させ、Claude Code からは Unix ドメインソケット経由で接続します。次の図は system unit の場合です。

```mermaid
flowchart TB
    subgraph sandbox["サンドボックス（エージェントのユーザー）"]
        claude["Claude Code"]
        socat["socat"]
    end
    subgraph systemd["systemd（サンドボックスの外）"]
        socket["redmine-mcp.socket<br>(Accept=yes)"]
        service["redmine-mcp@.service<br>(DynamicUser=yes)"]
        cred[("暗号化 Credential<br>/etc/credstore.encrypted")]
    end
    redmine["Redmine"]

    claude <-->|"stdin / stdout"| socat
    socat <-->|"Unix ドメインソケット"| socket
    socket <-->|"stdin / stdout"| service
    cred -->|"LoadCredentialEncrypted=<br>復号して %d に置く"| service
    service <-->|"HTTPS"| redmine
```

Claude Code からは、socat が普通の stdio MCP サーバーに見えます。socat は stdin / stdout をソケットにつなぐだけです。接続があるたびに、systemd が `redmine-mcp` を 1 つ起動し、ソケットをその stdin / stdout にします。

### トークンが隔離される仕組み

1. **キーは暗号化して置く**
   - API キーは `systemd-creds encrypt` で暗号化した Credential として保存します。平文のファイルは作りません。
   - system unit の場合、暗号化に使う鍵（`/var/lib/systemd/credential.secret`）も Credential のファイル（`/etc/credstore.encrypted/`）も root しか読めません。
2. **復号したキーはそのサービスだけに渡す**
   - サービスの起動時に、systemd が `LoadCredentialEncrypted=` で Credential を復号します。
   - 復号したキーは、そのサービス専用のディレクトリ（`$CREDENTIALS_DIRECTORY`、unit では `%d`）に置かれます。このディレクトリはスワップされないメモリ上にあり、そのサービスの UID しか読めません。
   - `redmine-mcp` には `REDMINE_APIKEY_FILE=%d/redmine-apikey` でファイルのパスだけを渡します。キーそのものは環境変数に入らないので、`/proc/<pid>/environ` や子プロセスから漏れません。
3. **MCP サーバーは別の UID で動かす**（system unit）
   - `DynamicUser=yes` にして、接続ごとに使い捨ての UID で動かします。
   - エージェントのユーザーとは UID が違うので、エージェントは MCP サーバーのメモリ、`/proc`、Credential のディレクトリを読めません。
   - `ProtectHome=yes` などで、MCP サーバーからホームディレクトリも見えなくしています。乗っ取られた場合に、ほかの秘密情報まで読まれないようにするためです。
4. **エージェントが触れるのはソケットだけ**
   - ソケットはエージェントのユーザーだけが接続できます（`0600`）。
   - 実行ファイルと unit は root の所有なので、エージェントが書き換えて、キーを読む別のプログラムに差し替えることはできません。

この結果、エージェントは MCP のツール経由で Redmine を操作できますが、API キーそのものは取り出せません。

ただし、守れるのは「キーを持ち出されて、セッションの外で使われること」だけです。セッション中にツール経由で権限を悪用されることは防げません。API キーには必要最小限の権限だけを持たせてください。

### system unit と user unit

unit は 2 種類あります。

| | system unit | user unit |
|---|---|---|
| unit ファイル | `systemd/system/` | `systemd/user/` |
| 実行ユーザー | `DynamicUser=yes`（接続ごとの使い捨て UID） | 自分のユーザー |
| インストール | `make install-system`（sudo を使う） | `make install-user`（sudo 不要） |
| アンインストール | `make uninstall-system` | `make uninstall-user` |
| ログ | `make logs-system` | `make logs-user` |
| ソケット | `/run/redmine-mcp.sock` | `$XDG_RUNTIME_DIR/redmine-mcp.sock` |
| 実行ファイル | `/opt/redmine-mcp/redmine-mcp`（root 所有） | `~/.local/bin/redmine-mcp` |
| 暗号化 Credential | `/etc/credstore.encrypted/redmine-apikey` | `~/.config/credstore.encrypted/redmine-apikey` |

- **system unit**：上の仕組みがすべて効きます。サンドボックスの設定に漏れがあっても、OS の権限で API キーが守られます。
- **user unit**：sudo は不要ですが、MCP サーバーがエージェントと同じ UID で動くので、3 番目の「別の UID で動かす」が効きません。API キーを守るには、サンドボックスで次の経路もふさぐ必要があります。
  - `$XDG_RUNTIME_DIR/bus` や systemd のユーザー用ソケット：`systemd-run --user` で、サンドボックスの外でコマンドを実行されてしまう
  - `~/.config/credstore.encrypted` と systemd の Credential 復号サービス：ユーザー用の Credential は、同じユーザーなら復号できる
  - MCP サーバーの `/proc/<pid>/`：PID 名前空間が分かれていなければ見える

### セットアップ

環境変数 `REDMINE_BASEURL` と `REDMINE_APIKEY` を設定した状態で、どちらかを実行します。

```bash
REDMINE_BASEURL=https://redmine.example.com REDMINE_APIKEY=xxxx make install-system
REDMINE_BASEURL=https://redmine.example.com REDMINE_APIKEY=xxxx make install-user
```

インストールでは次の処理を行います。

1. ビルドして実行ファイルを配置する
2. `REDMINE_APIKEY` を `systemd-creds encrypt` で暗号化 Credential にする
3. unit を配置して、`redmine-mcp.socket` を有効にする
   - service の `@REDMINE_BASEURL@` は、`REDMINE_BASEURL` の値に置き換える
   - system unit の socket の `@CLIENT_USER@` は、インストールを実行したユーザーに置き換える（`CLIENT_USER=` で変更可）。接続できるのはこのユーザーだけ

Claude Code からは、socat 経由で接続します。このディレクトリの `.mcp.json` は system unit 用です。

```json
{
  "mcpServers": {
    "redmine": {
      "type": "stdio",
      "command": "/usr/bin/socat",
      "args": ["STDIO", "UNIX-CONNECT:/run/redmine-mcp.sock"]
    }
  }
}
```

user unit の場合は、接続先を `UNIX-CONNECT:${XDG_RUNTIME_DIR}/redmine-mcp.sock` に変えてください。

サンドボックスを使う場合は、サンドボックスの中からこのソケットに接続できるように許可してください。

### 動作確認

```bash
printf '%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}' \
  '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
  '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"redmine_get","arguments":{"path":"/issues.json","query":{"limit":"1"}}}}' \
  | socat -t 5 STDIO UNIX-CONNECT:/run/redmine-mcp.sock   # user unit なら $XDG_RUNTIME_DIR/redmine-mcp.sock

make logs-system   # user unit なら make logs-user
```

### 注意

- エージェントが sudo を使える場合や、API キーの元（`pass` など）を読める場合は、隔離の意味がなくなります。エージェント側からのアクセスも遮断してください。
- Claude Code をサンドボックスの中で動かす場合、Claude Code 自体が読む `~/.claude/.credentials.json` はサンドボックスで隠せません。そこに保存される Slack などのリモート MCP のトークンは、エージェントから読めるままです。
- system unit の暗号化に使う鍵（`/var/lib/systemd/credential.secret`）は、暗号化されていないディスクにあると警告が出ます。ディスクを直接読める人からは守れません。
- インストールを実行したシェルの履歴や環境変数に、API キーが残らないよう注意してください。
- API キーを更新したときは、インストールを再実行して暗号化 Credential を作り直してください。
