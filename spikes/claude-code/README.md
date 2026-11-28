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

`-stream-input` はstdinを同じCLIプロセスへ転送し、`--input-format stream-json` を指定する。以下のパイプ入力で、CLIが同一プロセスの2ターンを処理し、EOF後に終了する。

```sh
cat <<'JSONL' | GO111MODULE=off go run . -stream-input
{"type":"user","message":{"role":"user","content":"Reply with exactly: first-turn-ok"},"parent_tool_use_id":null}
{"type":"user","message":{"role":"user","content":"Reply with exactly: second-turn-ok"},"parent_tool_use_id":null}
JSONL
```

`SDKUserMessage`に沿うJSONL形式で実地検証し、前の応答を保持した2ターン、各ターンの`result`と`rate_limit_event`、stdin EOF後の`terminal: completed`を確認した。TTYから直接stdinを渡した場合はprint modeの入力不足エラーになったため、実地確認ではパイプ経由にする。これは人間が共有したClaude Code 2.1.330 / Linux amd64での結果で、このPRではAPI要求を実行していない。

### 人間応答を受けるPermissionRequest Hookの実地確認

`-permission-hook-test` は公式CLIの`PermissionRequest` command hookを使った小さな実地検証である。開始時にOSの一時ディレクトリ（通常は`/tmp`）へ専用の0700一時ディレクトリと0600 settings JSONを作り、Hook実行ファイルはこのGoプロセス自身を指定する。終了時に設定とテストファイルを含む一時ディレクトリを削除する。

次のコマンドはモデル要求を送るため、このPR作業中には実行していない。人間が正規ログイン済みのClaude Code環境で実行し、Hookの質問で`y`、`n`、または何も入力せず10秒待つ試験をそれぞれ行う。`y`は一回だけ許可、`n`と無応答は拒否となる。各実行の最後に`permission_test: target_state=created|absent|unknown`を表示する。質問に表示される`Before: target absent`、Hookが返した判断、最後の状態を記録する。質問が表示されなかった場合、または状態が`unknown`の場合は有効な結果として扱わない。各コマンド実行はモデル要求を発生させる。

```sh
cd spikes/claude-code
GO111MODULE=off go run . -permission-hook-test -cli claude
```

次の境界を実装と回帰テストで固定している。

- `PreToolUse` HookはBash要求ごとに呼ばれ、テスト固有の`touch <専用パス>`との完全一致だけを通常の権限判断へ進める。それ以外のBash要求、不正JSON、Hook入力エラーはdenyする。CLIの作業ディレクトリも専用一時ディレクトリにする。
- `PermissionRequest` HookはClaude Codeが権限判断を必要とした要求でのみ呼ばれる。Hookが要求を完全一致で確認し、対象ファイルがまだ存在しないことを確認してから人間へ尋ねる。
- Hookは要求JSONをstdinから読み、応答は`hookSpecificOutput.hookEventName=PermissionRequest`と`decision.behavior=allow|deny`でstdoutへ返す。`updatedPermissions`は返さないため許可ルールは保存しない。
- 人間への質問はHookプロセスが`/dev/tty`を直接開いて表示する。Claude CLIのstdinはJSON入力に使われるため、Hook応答は人間のTTY入力だけから受け付ける。
- `--restricted --settings <一時JSON> --strict-mcp-config --tools Bash`で起動し、ユーザー/プロジェクト/ローカル設定とMCP接続を避ける。`--permission-prompts none`に加え、両Hookの`onFailure: block`でprompt fallbackとHook起動失敗時の実行を防ぐ。Claudeの作業ディレクトリはHookとテスト対象だけを置く専用一時領域で、プロンプトも固定の一回の操作に限定する。管理ポリシーはCLI側で維持される。
- Hook timeoutは公式契約どおり秒単位で設定する。Hook実行は15秒、TTYの人間応答待ちは10秒であり、異なるタイマーとしている。
- これはCLI Hookによる検証であり、OSレベルの隔離ではない。専用ディレクトリとHookは意図しない要求を抑止・検出するためのものとして扱い、承認質問なしに対象が作成された場合は管理ポリシー等による可能性を記録して検証を無効とする。

`PermissionRequest`はtool使用の許可判断向けHookで、`AskUserQuestion`への回答を表すものではない。人間入力は上記のstream-json turnとして別に確認する。SDKの`canUseTool`は別候補だが、この検証では依存・ランタイムを追加しない。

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
- Claude Code 2.1.330 / Linux amd64でTTYへ直接入力したprint modeは入力不足エラーになった。SDKUserMessage形式のJSONLをパイプ入力すると受理され、同一プロセスの2ターンで前ターンの応答内容も保持した。両ターンで`result`と`rate_limit_event`を受け取り、stdin EOF後は`terminal: completed`で終了した。
- `Bash(pwd)`の許可と未許可の`touch`拒否を確認した。`permission_denied`イベント、`denials=1`、対象ファイルが未作成であることを観測した。
- SIGINTで実行を停止し、同じsessionを再開できた。停止後のCLI `result` は`error_during_execution`かつ`is_error=true`だった。観測した`exit status 1`は`go run`側の表示で、Claude Code子プロセスのexit codeは直接取得していない。停止要求後の一般エラーは中断と断定せず、子プロセス終了情報・固定subtypeと分けて原因未確定の失敗として扱う。
- CLIの自動バックグラウンド化で、SIGINTより前にBashのsuccess resultが返る場合があった。`CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1`を設定した前景実行で中断を確認した。バックグラウンドタスクを含むsessionの再開では複数の`result`イベントが届いた。spikeは到着順にすべて記録し最後のresultを終端判定へ渡すが、resultをturn/taskへ対応付けるIDは観測しておらず、この選択はヒューリスティックである。先行successと後続通知が同一作業の終端かは区別できない。
- SIGKILL後も同じsessionを再開できたが、sleep子プロセスが残った。プロセスツリーの回収はIssue #7へ引き継ぐ。
- `rate_limit_event.rate_limit_info`から`status`、`resetsAt`、`rateLimitType`、`overageStatus`、`overageDisabledReason`、`isUsingOverage`、および`unifiedWindows.five_hour`/`seven_day`の`utilization`、`resetsAt`、`status`を観測した。パーサは各値を任意項目として扱い、未知のfield/windowを無視する。実値はログ・Issue/PRへ転載しない。
- Claude Code 2.1.330の`--help`で`--permission-prompts`、`--input-format stream-json`、`--strict-mcp-config`、`--restricted`、`--safe-mode`を確認した。公式仕様上`--safe-mode`はMCPを読み込まない。PermissionRequest検証では`--restricted`でユーザー/プロジェクト/ローカル設定を避け、一時`--settings`だけを指定し、`--strict-mcp-config`でMCPを無効にする。管理ポリシーは適用される。
- 実API試行は行っていないため、PermissionRequest Hookを介した実際の人間許可/拒否・timeout時のCLI挙動は未確認。CLI stream-json入力形式は上記のとおり2.1.330実機で受理を確認した。Hook検証コマンドは一時設定だけを使い、Hook側の不正要求・TTY不在・人間無応答はdenyを返す。
- 利用枠イベントは人間による実地観測済み。`claude auth status`だけでは残り利用枠は得られず、本文の値はアカウント状態に依存する。
- 以前のAPI retryで観測したエラー原因は特定できていない。retryカテゴリとHTTP statusはイベントに含まれる場合だけ安全な固定分類で記録し、元のAPI要求や認証情報から原因を推測しない。
- 偽CLIで正常/失敗result、停止要求後の失敗、exit 130単体、直接SIGINT、SIGTERM、中断result、複数resultのsuccess/failure競合、rate limit情報の欠損/未知形式/不正な型、PermissionRequestの対象要求一致・不一致、明示allow/deny/timeoutの判定、Hook出力JSON、一時設定生成、空白を保つdelta出力を確認する。Claude Code本体の実承認フローは未実施。
- Linux amd64上でテスト・vetを実行し、Linux amd64/arm64向けにGoバイナリをクロスビルドした。ARM64実機・Claude Code CLIのARM64実行は未確認。

## 検証コードの契約

- Claude Codeをサブプロセスとして起動し、stdoutには本文text deltaだけを書き、stderrに診断情報を出す。
- stream-jsonからsession ID、すべてのresultイベント、retryカテゴリとHTTP status、利用枠イベントを観測する。最後のresultを暫定的な終端候補として扱い、欠損値・HTTP応答なし・未知の利用枠fieldを区別する。resultはturnに紐づけないため、到着順だけで複数resultを相関できない。
- `-resume` はCLIの `--resume SESSION_ID` に対応する。`-interrupt-after` はSIGINT、`-kill-after` は強制終了を送り、後者は意図的に非ゼロ終了する。
- `dontAsk` は確認が必要な要求を拒否する。設定ルールや読み取り専用操作は許可される場合があり、OS隔離の代替にはならない。
- `-stream-input` はstdinをCLIへ転送し、`--input-format stream-json` を指定する。
- `-permission-hook-test`は短命の一時設定にcommand型`PreToolUse` / `PermissionRequest` Hookを登録する。PreToolUseは固定コマンド以外をdenyし、PermissionRequestはTTYからの一回のy/n回答を受ける。未応答・不一致・TTY不在・不正要求はdenyし、Hook failureはblockする。許可ルールは保存しない。

Codex App Server検証と共通なのはGoから公式CLIを起動すること、stdout/stderrの分離、セッション識別子と終了状態の観測、タイムアウトとプロセス停止の扱い。Claude Code固有なのは `-p` / stream-jsonイベント形式、`--resume`、権限モード・許可ツール指定、認証/サブスクリプションのCLI状態である。共通アダプター、永続化、承認UIは含めない。

## 公式資料

- [Claude Code CLI reference](https://code.claude.com/docs/en/cli-reference)
- [Claude Code Hooks reference: PreToolUse and PermissionRequest](https://code.claude.com/docs/en/hooks#pretooluse)
- [Run Claude Code programmatically](https://code.claude.com/docs/en/headless)
- [Configure permissions](https://code.claude.com/docs/en/permissions)
- [Claude Agent SDK](https://docs.anthropic.com/en/docs/claude-code/sdk)
- [Agent SDK permissions](https://code.claude.com/docs/en/agent-sdk/permissions)
- [Agent SDK approvals and user input](https://code.claude.com/docs/en/agent-sdk/user-input)
- [Agent SDK TypeScript reference: SDKUserMessage](https://code.claude.com/docs/en/agent-sdk/typescript#sdkusermessage)

この後続PRはREADMEの実地結果、GoのHook・観測/判定コード、回帰テストの順に読む。Issue #5はPermissionRequest Hookの実環境承認を人間が確認するまで未完了とする。
