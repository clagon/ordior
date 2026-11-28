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

### Claude Codeへ送る人間入力の実地確認

`-stream-input` はstdinを同じCLIプロセスへ転送し、`--input-format stream-json` を指定する。Claude Codeは各メッセージを改行終端のJSONLとして受け取る。公式CLI資料は入力メッセージの完全なwire schemaを定義していないため、以下は公式Agent SDKの`SDKUserMessage`を参考にした実地確認候補であり、CLI契約とはみなさない。

まず偽CLIで安全に検証する。Claude Code実地検証では、人間が利用枠と実行内容を確認してから別ターミナルで開始する。これはモデル要求を送るため、このPRでは実行していない。

```sh
GO111MODULE=off go run . -stream-input
```

次のJSONLを1行ずつ入力する。1行目に対する`result`とプロセス継続を確認後、2行目を入力する。2回目の`result`を確認したらCtrl-Dでstdinを閉じ、終了結果を確認する。認証情報・session IDは共有しない。

```json
{"type":"user","message":{"role":"user","content":"Reply with exactly: first-turn-ok"},"parent_tool_use_id":null}
{"type":"user","message":{"role":"user","content":"Reply with exactly: second-turn-ok"},"parent_tool_use_id":null}
```

公式CLI資料で保証されるのはprint modeの`--input-format stream-json`と改行終端JSONLまでである。入力形式が拒否されるか、最初のresult後にプロセスが終了する場合はCLI入力streamを成立と扱わず、CLIバージョンとエラーを記録する。

### MCP permission promptの制約と調査手順

以前の例で示した`verification-mcp.json`と`mcp__permissions__approve`は実体のない仮名だったため、実地検証コマンドとして削除した。現行CLI資料はpermission toolの**応答**契約（単一のtext blockに`{"behavior":"allow"}`または`{"behavior":"deny","message":"..."}`）を定義するが、CLIがhostへ渡す要求引数schemaは公開資料で確認できず、Claude Code 2.1.330実機の確認も未実施である。この要求契約を推測してMCP host/configを作ると承認対象を誤認して実行を許す恐れがあるため、このspikeにはhostを含めない。

次のコマンドはモデル/API呼び出しなしで実行できる。管理ポリシーを変更せず、CLIローカルhelpで必要flagを確認する。

```sh
claude --version
claude --help | rg -n -- '--restricted|--strict-mcp-config|--mcp-config|--permission-prompts|--permission-prompt-tool|--input-format'
```

この作業環境のClaude Code 2.1.330では`--restricted`、`--strict-mcp-config`、`--mcp-config`、`--permission-prompts`、`--input-format`は`--help`に表示された。`--permission-prompt-tool`はhelpには表示されなかったが、`claude --permission-prompt-tool mcp__permissions__approve --version`は2.1.330を返した（version表示で終了し、認証状態を参照せずAPI要求も送らない）。公開CLI referenceには同flagの記載がある。利用環境で同じparse-only確認が通らない場合、承認モードを実行しない。

公開CLI資料では`--permission-prompt-tool`がMCP toolへ要求を転送し、`--permission-prompts host`がhostからの応答を有効にする。応答欠損・タイムアウト・切断を許可扱いするfallbackは設けない。ただし、要求引数schemaと実MCP呼出しのfail-closed挙動は未検証である。人間が実地検証を始める前に要求schemaを公式資料または2.1.330の観測で確定し、一時ディレクトリ内の固有`touch`要求について、要求受信・応答前のファイル不在・allow後だけ作成・deny/応答欠損/timeout/切断時のファイル不在を確認する。`pwd`は許可要求の試験に使わない。自動allow、恒久許可、モデル自身の承認、実環境ファイルへの操作は禁止する。

CLI方式が検証できない場合の比較候補は公式Agent SDKである。SDKの`canUseTool` callbackはtool名とtool inputを受け、承認と`AskUserQuestion`を同じcallbackから区別できる。SDK streaming input APIは後続user messageを送れる。ただしSDKは依存・ランタイム追加となり、本PRでは導入しない。CLIの`AskUserQuestion`はpermission prompt toolと別の人間入力条件で、現在の`--tools Bash,Read` allowlistでは公開されない。SDK採用条件は、CLI承認要求schemaまたは後続入力が実機で確認できず、Issue #5の目的に必要な場合に、人間が追加依存と認証形態を判断した後とする。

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
- SIGINTで実行を停止し、同じsessionを再開できた。停止後のCLI `result` は`error_during_execution`かつ`is_error=true`だった。観測した`exit status 1`は`go run`側の表示で、Claude Code子プロセスのexit codeは直接取得していない。停止要求後の一般エラーは中断と断定せず、子プロセス終了情報・固定subtypeと分けて原因未確定の失敗として扱う。
- CLIの自動バックグラウンド化で、SIGINTより前にBashのsuccess resultが返る場合があった。`CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1`を設定した前景実行で中断を確認した。バックグラウンドタスクを含むsessionの再開では複数の`result`イベントが届いた。spikeは到着順にすべて記録し最後のresultを終端判定へ渡すが、resultをturn/taskへ対応付けるIDは観測しておらず、この選択はヒューリスティックである。先行successと後続通知が同一作業の終端かは区別できない。
- SIGKILL後も同じsessionを再開できたが、sleep子プロセスが残った。プロセスツリーの回収はIssue #7へ引き継ぐ。
- `rate_limit_event.rate_limit_info`から`status`、`resetsAt`、`rateLimitType`、`overageStatus`、`overageDisabledReason`、`isUsingOverage`、および`unifiedWindows.five_hour`/`seven_day`の`utilization`、`resetsAt`、`status`を観測した。パーサは各値を任意項目として扱い、未知のfield/windowを無視する。実値はログ・Issue/PRへ転載しない。
- Claude Code 2.1.330の`--help`で`--permission-prompts`、`--input-format stream-json`、`--strict-mcp-config`、`--restricted`、`--safe-mode`を確認した。`--permission-prompt-tool`はhelpに表示されないが、parse-onlyの`--version`確認では受理された。公式CLI referenceにも同flagが記載される。公式仕様上`--safe-mode`はMCPを読み込まない。承認検証モードは`--restricted`でユーザー/プロジェクト/ローカル設定を外し、`--strict-mcp-config`と明示した設定ファイルだけを渡す。
- 実API試行は行っていないため、専用MCPを使った実際の承認/拒否・応答欠損・timeout・切断時のCLI挙動、およびCLI stream-json入力wire formatは未確認。permission prompt toolの戻り値形式は公開資料で確認したが、要求引数schemaは確認できずhost/configは含めていない。`--permission-prompts none`の拒否経路と人間の判断を受ける`host`経路は別モードとして扱う。
- 利用枠イベントは人間による実地観測済み。`claude auth status`だけでは残り利用枠は得られず、本文の値はアカウント状態に依存する。
- 以前のAPI retryで観測したエラー原因は特定できていない。retryカテゴリとHTTP statusはイベントに含まれる場合だけ安全な固定分類で記録し、元のAPI要求や認証情報から原因を推測しない。
- 偽CLIで正常/失敗result、停止要求後の失敗、exit 130単体、直接SIGINT、SIGTERM、中断result、複数resultのsuccess/failure競合、rate limit情報の欠損/未知形式/不正な型、明示MCPモードのCLI引数、空白を保つdelta出力を確認する。Claude Code本体の実承認フローは示さない。
- Linux amd64上でテスト・vetを実行し、Linux amd64/arm64向けにGoバイナリをクロスビルドした。ARM64実機・Claude Code CLIのARM64実行は未確認。

## 検証コードの契約

- Claude Codeをサブプロセスとして起動し、stdoutには本文text deltaだけを書き、stderrに診断情報を出す。
- stream-jsonからsession ID、すべてのresultイベント、retryカテゴリとHTTP status、利用枠イベントを観測する。最後のresultを暫定的な終端候補として扱い、欠損値・HTTP応答なし・未知の利用枠fieldを区別する。resultはturnに紐づけないため、到着順だけで複数resultを相関できない。
- `-resume` はCLIの `--resume SESSION_ID` に対応する。`-interrupt-after` はSIGINT、`-kill-after` は強制終了を送り、後者は意図的に非ゼロ終了する。
- `dontAsk` は確認が必要な要求を拒否する。設定ルールや読み取り専用操作は許可される場合があり、OS隔離の代替にはならない。
- `-stream-input` はstdinをCLIへ転送し、`--input-format stream-json` を指定する。
- `-permission-mcp-config` と`-permission-prompt-tool`を両方指定した場合だけ、`--restricted`と`--strict-mcp-config`で明示MCP接続を試みる。ただしサンプルMCP hostはなく、CLI要求引数schemaと実承認は未検証。通常の許可ルールとの併用は拒否する。

Codex App Server検証と共通なのはGoから公式CLIを起動すること、stdout/stderrの分離、セッション識別子と終了状態の観測、タイムアウトとプロセス停止の扱い。Claude Code固有なのは `-p` / stream-jsonイベント形式、`--resume`、権限モード・許可ツール指定、認証/サブスクリプションのCLI状態である。共通アダプター、永続化、承認UIは含めない。

## 公式資料

- [Claude Code CLI reference](https://code.claude.com/docs/en/cli-reference)
- [Claude Code error reference: permission prompt return contract](https://code.claude.com/docs/en/errors#permission-prompt-tool-returned-an-invalid-result)
- [Run Claude Code programmatically](https://code.claude.com/docs/en/headless)
- [Configure permissions](https://code.claude.com/docs/en/permissions)
- [Claude Agent SDK](https://docs.anthropic.com/en/docs/claude-code/sdk)
- [Agent SDK permissions](https://code.claude.com/docs/en/agent-sdk/permissions)
- [Agent SDK approvals and user input](https://code.claude.com/docs/en/agent-sdk/user-input)
- [Agent SDK TypeScript reference: SDKUserMessage](https://code.claude.com/docs/en/agent-sdk/typescript#sdkusermessage)

この後続PRはREADMEの実地結果、Goの観測・判定コード、回帰テストの順に読む。Issue #5は実環境での承認ホストとCLI入力形式を確認するまで未完了とする。
