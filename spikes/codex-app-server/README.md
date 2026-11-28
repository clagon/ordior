# Codex App Server 技術検証

Go から `codex app-server --listen stdio://` を起動し、JSON-RPC の初期化、スレッド生成、1ターンの実行を観測する最小 spike。

## 再現手順

Codex CLI がインストール済みでログイン済みの環境で実行する。

```sh
codex --version
GO111MODULE=off go run main.go
```

任意の無害な入力は `-prompt` で指定できる。検証時は `Reply with exactly: app-server-ok` を使用した。CLI の認証情報を子プロセスへ継承させるため、認証トークン自体は読み出したり出力したりしない。

## 観測結果

- 実施日: 2026-11-28
- 環境: Codex CLI 0.172.0、Go 1.26.2、Linux x86_64 (WSL2)
- `initialize` が成功し、`initialized` 通知後に `thread/start` がスレッドIDを返した。
- `turn/start` の応答後、`turn/started`、`item/started`、`item/completed`、`item/agentMessage/delta`、`thread/tokenUsage/updated`、`account/rateLimits/updated`、`turn/completed` を受信した。最終本文は `app-server-ok`。
- `account/rateLimits/updated` は成功ターン中に観測した。これは利用枠関連イベントを購読できる証拠であり、枠超過時のエラー挙動は確認していない。
- Codex CLI が ChatGPT にログイン済みの環境でサーバーを起動し、ターンが成功した。資格情報をどのファイル/環境変数から受け渡したかは調査・記録していない。
- テスト対象は x86_64 のみ。ARM64 の実行可否は未確認。

## 未確認・制約

- `turn/interrupt`、プロセス異常終了後の状態、別プロセスでの `thread/resume` は未検証。再開にはスレッドIDを保存し、再起動したサーバーで resume を呼ぶ構成を追加検証する。
- 権限要求を発生させるツール呼び出しは実行していない。スキーマ上はサーバーからの承認要求を JSON-RPC server request として受け、対応する応答を返す必要がある。承認UIと拒否/許可の結果は未検証。
- 受信したレート制限更新は観測できたが、利用枠を使い切らずに限度到達時のエラーは確認していない。
- この spike は通知を標準出力へ表示する検証用クライアントであり、承認要求の応答、再接続、キャンセル、永続化を実装していない。

## Go アダプターに必要な最小契約

1. CLI プロセスを起動し、stdin/stdout の newline-delimited JSON-RPC を維持する。stderr は診断用に別経路で扱う。
2. `initialize` に安定した `clientInfo` を渡し、成功後に `initialized` を通知する。
3. `thread/start` の返す thread ID を保持し、`turn/start` に渡す。
4. 応答IDを通知と照合しながら、delta・アイテム状態・エラー・完了状態・利用枠イベントをストリームとして利用側へ渡す。`turn/completed` の status を確認する。
5. `turn/interrupt`、スレッド再開、承認 server request とその応答、プロセス終了状態を明示的に扱う。これらの契約は本 spike では未実装・未検証。

## 参照

- [Codex App Server protocol](https://developers.openai.com/codex/app-server/)
- [Codex App Server SDK guidance](https://developers.openai.com/codex/sdk/)
