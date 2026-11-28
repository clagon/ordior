# Codex App Server 技術検証

Go から `codex app-server --listen stdio://` を起動し、JSON-RPC のスレッド・ターン・承認ライフサイクルを確認する最小 spike。

## 再現

Codex CLI がインストール済みでログイン済みの環境を使う。検証した環境は Codex CLI 0.172.0、Go 1.26.2、Linux x86_64 (WSL2)。ログイン状態はCLIから子プロセスへ継承され、資格情報自体を読み出したり記録したりせずにターンが完了した。

```sh
codex --version
GO111MODULE=off go run . -prompt 'Reply with exactly: app-server-ok'
```

本クライアントはプロセスごとに新しいthreadを作り、完了時にthread IDとturn IDを表示する。各試行のthread IDを記録し、別プロセスから再開する。

```sh
GO111MODULE=off go run . -resume THREAD_ID -prompt 'Reply with exactly: resumed-ok'
```

割り込みと実行中のプロセス終了は、それぞれ次のオプションで再現する。どちらも長いモデル作業の完了を待たずに状態を確認する目的で、無害な `sleep` を使う。

```sh
GO111MODULE=off go run . -approval ask -interrupt-after 8s -prompt 'Use the shell to run `sleep 45`, then reply exactly: slept.'
GO111MODULE=off go run . -approval ask -kill-server-after 8s -prompt 'Use the shell to run `sleep 45`, then reply exactly: slept.'
```

`-kill-server-after` は異常終了を検証するため意図的に非ゼロ終了する。表示されたthread IDを `-resume` に渡し、新しいプロセスで再開できるかを確認する。

コマンド承認は `approvalPolicy=untrusted` と read-only sandbox を使い、読み取りだけの `pwd` で再現する。承認の自動accept機能はない。`-approval ask` は要求内容全体を表示して標準入力を待つため、command・cwd・reasonなどを確認してから `accept` / `decline` / `cancel` を入力する。表示に必要なcommand・cwd・item IDが欠けた要求は自動拒否し、未対応の要求methodはエラー終了する。非対話での既定値は `-approval decline`。

```sh
GO111MODULE=off go run . -approval ask -prompt 'Use the shell to run `pwd`, then reply exactly: approved.'
```

## 観測結果

- `initialize`、`initialized`、`thread/start`、`turn/start` が成功し、別プロセスからの `thread/resume` は同じthread IDを返した。再開したthreadで追加ターンも完了した。
- 通常ターンでは `item/agentMessage/delta`、`thread/tokenUsage/updated`、`account/rateLimits/updated`、`turn/completed` を受け、最終status `completed` を確認した。
- `turn/interrupt` は要求応答後、対象turn IDについて `turn/completed.status=interrupted` を返した。
- sleep実行中にapp-server子プロセスをkillすると、Go側は `signal: killed` を観測し、`turn/completed` が届かない異常終了として非ゼロ終了した。そのthread IDを使い別プロセスから再開し、新しいターンが完了した。中断された元のsleep処理が再開後に継続するかは確認していない。
- `item/commandExecution/requestApproval` はJSON-RPC server requestとして到着し、request ID `0` を応答にそのまま使った。人が表示された要求を確認してacceptすると `pwd` が実行され、declineすると拒否エラーとturn完了を観測した。
- CLIログイン済みの環境でターンが完了し、`account/rateLimits/updated` を観測した。資格情報の保存先・内部受け渡しや枠超過時の応答は未調査。意図的に利用枠を消費していない。
- 試験環境はLinux x86_64のみ。ARM64は未確認。

## エラー境界とテスト

JSON-RPC応答を要求IDで照合し、RPC errorを呼び出し元へ返す。全体タイムアウト、JSON decode/EOFエラーを設け、異常終了時は子プロセスをkillして `Wait` する。完了通知はthread ID・turn IDを照合し、`completed`、`interrupted`、`failed` を区別する。失敗・予期しない割り込みは非ゼロ終了する。未対応のserver requestも無視せずエラーにする。

```sh
GO111MODULE=off go test -race ./...
GO111MODULE=off go vet ./...
```

偽peerを使うテストで、通知を挟んだ応答ID照合、RPC errorの伝播、応答なしのtimeout、承認server requestへの同一ID応答、terminal status、別turn IDの拒否を確認する。

## Go アダプターに必要な最小契約

1. stdioのnewline-delimited JSON-RPCを維持し、stderrは別経路で扱う。
2. `initialize` と `initialized` の後、`thread/start` または `thread/resume` のthread IDを保持して `turn/start` に渡す。
3. server request とnotificationを区別し、承認要求には同じrequest IDで決定を応答する。人間の判断待ちを実行中のturnとは別に表現する。
4. delta、エラー、token/rate limit更新を流し、thread ID・turn IDが一致する完了状態を確認する。
5. timeout、`turn/interrupt`、子プロセス終了を観測し、必要なら保存済みthread IDで再開する。

この spike は使い捨ての検証用クライアントであり、永続化、自動再開、承認UI、ARM64、レート制限超過時の方針は実装していない。

## 参照

- [Codex App Server protocol](https://developers.openai.com/codex/app-server/)
- [Codex App Server SDK guidance](https://developers.openai.com/codex/sdk/)
