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

成功時は本文のtext deltaをstdoutへそのまま出力し、イベント・result・session IDをstderrへ表示する。session IDを保存して別プロセスから再開できる。

```sh
GO111MODULE=off go run . -resume SESSION_ID -prompt 'Reply with exactly: resumed-ok'
```

このクライアントは `dontAsk` と `--permission-prompts none` を使う。どちらも確認待ちの要求を拒否する設定で、人間が応答する経路ではない。Claude Codeの許可ルールや読み取り専用コマンドは別に適用されるため、これだけで隔離・完全拒否が成立するとは扱わない。無害な読み取り操作を許可ルールに追加する場合は、範囲を絞って指定する。

```sh
GO111MODULE=off go run . -allowed-tools 'Bash(pwd)' -prompt 'Run pwd and report its output.'
```

CLIの人間入力ストリームを無害な偽CLIで検証するには、`-stream-input` を指定し、stdinにCLIの `stream-json` 入力を渡す。Claude Code 2.1.330の `--help` は `--input-format stream-json` を「realtime streaming input」と案内するが、公式リファレンスは入力JSONのメッセージスキーマを定義していない。このspikeはstdinをそのまま渡すだけで、wire formatの互換性は実CLIで未確認。

承認ホストのCLI起動引数を確認するには、利用者が作成した専用MCP設定とprompt toolを明示して実行する。実APIを使うため、このコマンドは受け入れ確認前に実行しない。

```sh
GO111MODULE=off go run . \
  -permission-mcp-config ./verification-mcp.json \
  -permission-prompt-tool mcp__permissions__approve \
  -prompt 'Run pwd only after I approve it.'
```

検証モードは `--restricted --strict-mcp-config --mcp-config <指定ファイル>` を使い、ユーザー/プロジェクト/ローカル設定を避けて、明示したMCPだけを接続する。管理者ポリシーは引き続き有効。`--safe-mode` はMCP自体を無効にするためpermission prompt toolとは併用しない。通常モードはこれまでどおり `--safe-mode`、`dontAsk`、`--permission-prompts none` の組み合わせで、未応答の権限要求を自動拒否する。

prompt toolの欠損応答・タイムアウト・切断を承認として扱うフォールバックはこのspikeに設けない。CLIのprompt tool/MCP呼び出しが完了しない場合は成功扱いにせず、明示的な応答だけをホスト側で判断する必要がある。今回の偽CLIテストは起動引数と分類境界だけを検証し、Claude Codeの実承認画面やMCPサーバー接続・応答までは確認していない。

公式Agent SDKは `canUseTool` callbackで承認判断を行い、streaming input APIで追加メッセージを送れる。CLIにもMCP permission prompt toolとstream-json入力のフラグがあるため、薄いGoラッパーで追加依存なしに試す選択肢は成立する。一方、現行CLIドキュメントはstream-json入力スキーマとprompt tool失敗時の完全な制御契約を明記していない。SDKへの移行条件は、実環境でCLI入力形式または承認のfail-closed挙動が確認できない場合とし、今回SDK依存は導入しない。

実行中の中断とプロセス異常終了は、次で再現できる。セッションIDが出力されてから停止し、再開可否を確認する。

```sh
GO111MODULE=off go run . -allowed-tools 'Bash(sleep *)' -interrupt-after 8s -prompt 'Run `sleep 45`, then reply exactly: slept.'
GO111MODULE=off go run . -allowed-tools 'Bash(sleep *)' -kill-after 8s -prompt 'Run `sleep 45`, then reply exactly: slept.'
GO111MODULE=off go run . -resume SESSION_ID -prompt 'Reply with exactly: resumed-ok'
```

これらの実コマンドはモデル要求を発生させる。利用枠を尊重し、必要な回数だけ実行する。出力のsession IDや環境固有の値をIssue/PRに記載しない。

## 実測結果

- 環境：Claude Code 2.1.330、Go 1.26.2、Linux amd64。Claude Codeの正規ログイン状態は `claude auth status` で `loggedIn=true`、`authMethod=claude.ai`、サブスクリプション種別 `pro` と確認した。メールアドレス、組織ID、認証データは保存していない。
- 実地検証で正常実行、stream-json、session ID取得、会話内容を保持した再開を確認した。
- `Bash(pwd)`の許可と未許可の`touch`拒否を確認した。`permission_denied`イベント、`denials=1`、対象ファイルが未作成であることを観測した。
- SIGINTで実行を停止し、同じsessionを再開できた。停止後のCLI `result` は`error_during_execution`かつ`is_error=true`だったため、結果エラーと停止要求を分けて終端状態を判定する。
- CLIの自動バックグラウンド化で、SIGINTより前にBashのsuccess resultが返る場合があった。`CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1`を設定した前景実行で中断を確認した。バックグラウンドタスクを含むsessionの再開では複数の`result`イベントが届いたため、最後に届いたresultを最終状態として扱う。
- SIGKILL後も同じsessionを再開できたが、sleep子プロセスが残った。プロセスツリーの回収はIssue #7へ引き継ぐ。
- `rate_limit_event.rate_limit_info`から`status`、`resetsAt`、`rateLimitType`、`overageStatus`、`overageDisabledReason`、`isUsingOverage`、および`unifiedWindows.five_hour`/`seven_day`の`utilization`、`resetsAt`、`status`を観測した。パーサは各値を任意項目として扱い、未知のfield/windowを無視する。実値はログ・Issue/PRへ転載しない。
- `claude --help`で`--permission-prompts`、`--permission-prompt-tool`、`--input-format stream-json`、`--strict-mcp-config`、`--restricted`、`--safe-mode`を確認した。公式仕様上`--safe-mode`はMCPを読み込まない。承認検証モードは`--restricted`でユーザー/プロジェクト/ローカル設定を外し、`--strict-mcp-config`と明示した設定ファイルだけを渡す。
- 実API試行は行っていないため、専用MCPを使った実際の承認/拒否・応答欠損・timeout・切断時のCLI挙動とstream-json入力のwire formatは未確認。`--permission-prompts none`の拒否経路と人間の判断を受ける`host`経路は別モードとして扱う。
- 利用枠イベントは人間による実地観測済み。`claude auth status`だけでは残り利用枠は得られず、本文の値はアカウント状態に依存する。
- 偽CLIで正常/失敗result、SIGINT・SIGTERM・exit 130、中断result、複数resultの最後を採用する動作、rate limit情報の欠損/未知形式、明示MCPモードのCLI引数、空白を保つdelta出力を確認する。Claude Code本体の実承認フローは示さない。
- Linux amd64上でテスト・vetを実行し、Linux amd64/arm64向けにGoバイナリをクロスビルドした。ARM64実機・Claude Code CLIのARM64実行は未確認。

## 検証コードの契約

- Claude Codeをサブプロセスとして起動し、stdoutには本文text deltaだけを書き、stderrに診断情報を出す。
- stream-jsonからsession ID、すべてのresultイベント、retryカテゴリとHTTP status、利用枠イベントを観測する。最後のresultを最終結果とし、欠損値・HTTP応答なし・未知の利用枠fieldを区別する。
- `-resume` はCLIの `--resume SESSION_ID` に対応する。`-interrupt-after` はSIGINT、`-kill-after` は強制終了を送り、後者は意図的に非ゼロ終了する。
- `dontAsk` は確認が必要な要求を拒否する。設定ルールや読み取り専用操作は許可される場合があり、OS隔離の代替にはならない。
- `-stream-input` はstdinをCLIへ転送し、`--input-format stream-json` を指定する。
- `-permission-mcp-config` と`-permission-prompt-tool`を両方指定した場合だけ、`--restricted`と`--strict-mcp-config`で明示MCPによる承認検証を起動する。通常の許可ルールとの併用は拒否する。

Codex App Server検証と共通なのはGoから公式CLIを起動すること、stdout/stderrの分離、セッション識別子と終了状態の観測、タイムアウトとプロセス停止の扱い。Claude Code固有なのは `-p` / stream-jsonイベント形式、`--resume`、権限モード・許可ツール指定、認証/サブスクリプションのCLI状態である。共通アダプター、永続化、承認UIは含めない。

## 公式資料

- [Claude Code CLI reference](https://code.claude.com/docs/en/cli-reference)
- [Run Claude Code programmatically](https://code.claude.com/docs/en/headless)
- [Configure permissions](https://code.claude.com/docs/en/permissions)
- [Claude Agent SDK](https://docs.anthropic.com/en/docs/claude-code/sdk)
- [Agent SDK permissions](https://code.claude.com/docs/en/agent-sdk/permissions)
- [Agent SDK approvals and user input](https://code.claude.com/docs/en/agent-sdk/user-input)

この後続PRはREADMEの実地結果、Goの観測・判定コード、回帰テストの順に読む。Issue #5は実環境での承認ホストとCLI入力形式を確認するまで未完了とする。
