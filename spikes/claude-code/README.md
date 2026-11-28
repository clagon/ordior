# Claude Code 技術検証

Go からインストール済みの公式 Claude Code CLI を起動し、非対話のstream-json、session ID、再開、中断、異常終了を観測するための最小spike。

## 再現手順

前提は Go と Claude Code CLI が導入済みで、Claude Codeの正規ログインが済んでいること。依存パッケージや認証情報の追加は不要。

```sh
claude --version
claude auth status
GO111MODULE=off go test -race ./...
GO111MODULE=off go vet ./...
GO111MODULE=off go run . -prompt 'Reply with exactly: claude-code-ok'
```

成功時は `system/init` と各ストリームイベント、result、session IDを表示する。session IDを保存して別プロセスから再開できる。

```sh
GO111MODULE=off go run . -resume SESSION_ID -prompt 'Reply with exactly: resumed-ok'
```

通常は `dontAsk` と `--permission-prompts none` を使い、確認が必要な操作を自動許可しない。無害な読み取り操作を明示的に許可する場合は、範囲を絞って指定する。

```sh
GO111MODULE=off go run . -allowed-tools 'Bash(pwd)' -prompt 'Run pwd and report its output.'
```

確認が必要なコマンドの拒否は、`-allowed-tools` から除外した状態で `--permission-mode dontAsk --permission-prompts none` を使う。`AskUserQuestion` による入力要求を含め、非対話実行で回答者がいない要求は許可されない。明示的な許可・拒否やユーザー入力の往復を検証する場合は、公式Agent SDKのpermission callbackを使う候補があるが、このspikeでは未実装。

実行中の中断とプロセス異常終了は、次で再現できる。セッションIDが出力されてから停止し、再開可否を確認する。

```sh
GO111MODULE=off go run . -allowed-tools 'Bash(sleep *)' -interrupt-after 8s -prompt 'Run `sleep 45`, then reply exactly: slept.'
GO111MODULE=off go run . -allowed-tools 'Bash(sleep *)' -kill-after 8s -prompt 'Run `sleep 45`, then reply exactly: slept.'
GO111MODULE=off go run . -resume SESSION_ID -prompt 'Reply with exactly: resumed-ok'
```

これらの実コマンドはモデル要求を発生させる。利用枠を尊重し、必要な回数だけ実行する。出力のsession IDや環境固有の値をIssue/PRに記載しない。

## 実測結果

- 環境：Claude Code 2.1.330、Go 1.26.2、Linux amd64。Claude Codeの正規ログイン状態は `claude auth status` で `loggedIn=true`、`authMethod=claude.ai`、サブスクリプション種別 `pro` と確認した。メールアドレス、組織ID、認証データは保存していない。
- `claude --help` と公式CLIリファレンスで `--print`、`--output-format stream-json`、`--verbose`、`--include-partial-messages`、`--resume` を確認した。stream-jsonはNDJSONで、`system/init` にsession metadataが含まれる。
- このGoクライアントの実行ではsession ID、`system/init`、`system/status` を受信した後、`system/api_retry` が続いた。90秒の全体タイムアウトでCLIプロセスは非ゼロ終了し、成功resultとturn完了は得られなかった。認証状態だけでは通信可能性・利用可能枠を保証しない。
- `claude auth status` はログイン方式とプラン種別を示すが、残り利用枠は示さなかった。今回の実行ではretryの詳細payloadを保存していないため、rate limit発生の有無は判断できない。Claude.aiプランの使用量上限や残量はこのspikeから観測できていない。
- 実APIの完了、別プロセスからの再開、SIGINT中断、異常終了後の再開、コマンド許可/拒否、ユーザー入力は未確認。タイムアウト後の追加API試行はしていない。
- 偽CLIを使い、正常result、`is_error=true`、SIGINTによる終了、SIGKILLによるresult前の異常終了を手動確認した。これはGoラッパーのプロセス処理だけを検証し、Claude Code本体の挙動を示さない。
- Linux amd64上でテスト・vetを実行し、Linux amd64/arm64向けにGoバイナリをクロスビルドした。ARM64実機・Claude Code CLIのARM64実行は未確認。

## 検証コードの契約

- Claude Codeをサブプロセスとして起動し、stderrをstdoutのNDJSONストリームから分離する。
- 成功したstream-json行を読み、session ID、result/error、retryカテゴリを観測する。JSON不正、timeout、非ゼロ終了を失敗として扱う。
- `-resume` はCLIの `--resume SESSION_ID` に対応する。`-interrupt-after` はSIGINT、`-kill-after` は強制終了を送り、後者は意図的に非ゼロ終了する。
- デフォルトの権限動作は拒否優先。`-allowed-tools` は検証用に明示されたツールだけを許可する。

Codex App Server検証と共通なのはGoから公式CLIを起動すること、stdout/stderrの分離、セッション識別子と終了状態の観測、タイムアウトとプロセス停止の扱い。Claude Code固有なのは `-p` / stream-jsonイベント形式、`--resume`、権限モード・許可ツール指定、認証/サブスクリプションのCLI状態である。共通アダプター、永続化、承認UIは含めない。

## 公式資料

- [Claude Code CLI reference](https://code.claude.com/docs/en/cli-reference)
- [Run Claude Code programmatically](https://code.claude.com/docs/en/headless)
- [Claude Agent SDK](https://docs.anthropic.com/en/docs/claude-code/sdk)
