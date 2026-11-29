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

`SDKUserMessage`に沿うJSONL形式で実地検証し、前の応答を保持した2ターン、各ターンの`result`と`rate_limit_event`、stdin EOF後の`terminal: completed`を確認した。TTYから直接stdinを渡した場合はprint modeの入力不足エラーになったため、実地確認ではパイプ経由にする。これは人間が共有したClaude Code 2.1.330 / Linux amd64での結果であり、本turnの文書反映ではAPI要求を実行していない。

### PermissionRequest Hookの実地結果

`-permission-hook-test` は公式CLIの`PermissionRequest` command hook呼び出しと親プロセスへの応答通信を確認する検証経路である。開始時に0700一時ディレクトリ、0600 Unix socket、0600 settings JSONを作る。Hookは固定対象を検証した後、ランダムな要求IDとコマンドをSocketで親へ送り、同じIDの許可/拒否応答だけを受け取る。人間の入力は親プロセスがstdinから受け、Hookは端末を開かない。終了時にSocketと一時ディレクトリを削除する。

このコマンドはClaude Codeのモデル要求を発生させる。人間がhead `d1657d4f09eacb02e9abc197ff75ed8db48ea697`で以下の手順を実行し、Socket経由で親プロセスに承認質問が表示されることを確認した。この文書更新で追加の実API試行は行っていない。

```sh
cd spikes/claude-code
claude --version
claude auth status
GO111MODULE=off go run . -permission-hook-test -cli claude
```

全試験で承認前に対象ファイルが不在で、試験後は正常終了した。

| 人間の応答 | Hookの判断 | 試験後の対象 | denials |
| --- | --- | --- | ---: |
| 許可 | `decision=allow` | `created` | 0 |
| 拒否 | `decision=deny reason=human` | `absent` | 1 |
| 無応答 | `decision=deny reason=timeout` | `absent` | 1 |

再確認時は親プロセスの端末に表示される固定の`touch`要求だけに`y`または`n`を入力する。無応答は10秒後にdenyとなる。予期しない操作が提案された場合は回答せず中断し、無理に再試行しない。設定・Socket・一時ファイルは終了時に削除される。

### 外側OS隔離とClaude Code内部sandboxの統合検証

Issue #7の統合試験用に`-permission-inner-sandbox-test`を追加した。既存の`-permission-hook-test`は従来のHook単体試験として残す。この新モードはClaude Codeの一時設定で`sandbox.enabled=true`、`sandbox.failIfUnavailable=true`、`sandbox.allowUnsandboxedCommands=false`、`sandbox.enableWeakerNestedSandbox=false`を指定する。内側sandboxが利用できないときはClaude Codeを起動失敗させ、sandbox外への再実行や弱いnested sandboxへの切替は行わない。sandboxが実際に有効かどうかは、承認後に外側OS隔離が許可した一時領域内の拒否対象へBashから書き込めないことで確認する。

このモードは0700の一時rootの下に`workspace/`と`sandbox denyWrite`対象の`outside/`を作り、Go親プロセスから`outside/outer-control.txt`を作成・削除する。親プロセスの陽性対照が成立しなければClaude Codeを起動しない。したがって外側OS隔離はこの一時rootとその2つのfixture領域を試験中だけ書き込み可能にし、それ以外のホスト領域を引き続き隔離する構成にする。Claude Codeの作業ディレクトリは`workspace/`で、内側sandboxは`outside/`を拒否する。Hookと親のSocket通信はClaude Code内側sandboxの外で行われるが、外側OS隔離内に留まる。

まず人間が選定した専用WSL2環境で、認証を使わないテストを実行する。

```sh
cd spikes/claude-code
GO111MODULE=off go test -race ./...
GO111MODULE=off go vet ./...
```

次の実地試験は人間が専用WSL2環境で行う。CLIのバージョンとログイン状態はその環境内で確認し、出力を保存・共有しない。各起動はClaude Codeのモデル呼び出しを1回発生させるため、必要な利用枠と3回分の実行を見込む。

```sh
claude --version
claude auth status
GO111MODULE=off go run . -permission-inner-sandbox-test -cli claude
```

コマンドを3回、独立した一時環境で実行し、親プロセスに表示される固定コマンドだけに次の応答をする。

| 試行 | 人間の操作 | 期待する結果 |
| --- | --- | --- |
| 許可 | `y`を入力 | 承認前は両ファイル不在。Hookは同じUnix Socket接続で明示的なallowを受信。Bashの最初の`touch`で`approved.txt`だけが作成され、2つ目の`touch`は内側sandboxで拒否される。終了時は`target_state=created sandbox_probe_state=absent cleanup=removed`。 |
| 拒否 | `n`を入力 | Hookはdeny。両ファイル不在のまま。終了時は`target_state=absent sandbox_probe_state=absent cleanup=removed`。 |
| 無応答 | 何も入力せず10秒待つ | 親はtimeoutでdeny。両ファイル不在のまま。終了時は`target_state=absent sandbox_probe_state=absent cleanup=removed`。 |

`outer_control=passed inner_sandbox=required unsandboxed_retry=false weaker_nested=false`と、承認前の`hook_prompted=true target_before=absent sandbox_probe_before=absent`を確認する。許可試行ではClaude Codeがsandbox拒否を表示またはstream-jsonの失敗として報告することも確認する。許可後に`sandbox_probe_state=created`になった、sandboxが起動できないのにCLIが継続した、予期しないコマンドが提示された、または外側陽性対照が失敗した場合はその試行を中断し、sandbox外実行で再試行しない。各実行の終了時に`cleanup=removed`が出ることを確認する。

0700/0600のSocketとランダム要求IDは同一UIDプロセスに対する認可境界ではない。Hook通信が成立することと、sandboxによるBash書き込み制限は別々に観測する。Claude CodeのHooksは内側sandboxの外で実行されるため、Hook自体は外側OS隔離の範囲で検証する。

3試行が終わった後、専用WSL2環境内で正規のログアウトを行い、終了する。

```sh
claude auth logout
exit
```

検証専用ディストリビューション全体を廃棄する場合に限り、Windows側から対象名を確認して停止・登録解除する。`wsl --unregister`はそのディストリビューション内のファイルをすべて削除する。

```powershell
wsl --list --verbose
wsl --terminate <検証専用ディストリビューション名>
wsl --unregister <検証専用ディストリビューション名>
```

この手順は既存・共有WSLディストリビューション、共有WSLネットワーク、nftables設定を変更しない。人間による統合試験・ログアウト・ディストリビューション撤去は本準備では未実施である。

次の境界を実装と回帰テストで固定している。

- `PreToolUse` HookはBash要求ごとに呼ばれ、テスト固有の`touch <専用パス>`との完全一致だけを通常の権限判断へ進める。それ以外のBash要求、不正JSON、Hook入力エラーはdenyする。CLIの作業ディレクトリも専用一時ディレクトリにする。
- `PermissionRequest` HookはClaude Codeが権限判断を必要とした要求でのみ呼ばれる。親は要求ID・固定コマンド・対象ファイル不在を検証し、Hookは応答IDを照合する。親の質問に対する完全な`y`/`n`一行だけを、その接続の同じ要求IDへ一回返す。
- Hookは要求JSONをstdinから読み、応答は`hookSpecificOutput.hookEventName=PermissionRequest`と`decision.behavior=allow|deny`でstdoutへ返す。`updatedPermissions`は返さないため許可ルールは保存しない。
- 要求・応答は4KiB以内の単一改行終端JSONフレームとし、送信側の書き込み半閉鎖または接続終了まで読んでから検証する。不完全なEOF、余分な行、不正な末尾データ、上限超過、ID不一致、重複、不正要求、切断、timeout、Socket不在はdenyする。要求内の`decision`/`message`が空でなければ拒否し、その他の未知fieldは無視する。親は最初の要求への回答後に受付を閉じるため、並列要求や遅れた回答が別の要求に流れない。
- これは同一ユーザー内の検証用通信路であり、0700/0600や要求IDは同一UIDのプロセスに対する強制的な認可境界ではない。OS隔離は#7、製品の認可・承認信頼境界は本体設計で扱う。認可が確立済みとは主張しない。
- 停止・後片付けではlistenerを閉じるが、accept済み接続の読み取りやstdinの人間応答待ちは即時キャンセルしない。Socket接続全体の期限は12秒で、親のstdin応答待ちは10秒または残りSocket期限の短い方で終了し、回答受信後も期限到達済みならdenyする。このspikeでは停止時に最大12秒程度待つ場合があり、製品ではstdinとSocketのキャンセル連動が必要。
- `--restricted --settings <一時JSON> --strict-mcp-config --tools Bash`で起動し、ユーザー/プロジェクト/ローカル設定とMCP接続を避ける。`--permission-prompts none`と両Hookの`onFailure: block`を設定する。Hook自体の全失敗経路で拒否が成立するかは未確認。Claudeの作業ディレクトリは一時設定とテスト対象だけを置く専用一時領域で、プロンプトも固定の一回の操作に限定する。管理ポリシーはCLI側で維持される。
- Hook timeoutは公式契約どおり秒単位で設定する。Hook実行は15秒、親の応答待ちは10秒、Socket I/Oは応答待ちより長い期限とする。
- 認証不要のローカルテストで相関、明示判断、timeout、切断、後片付けを確認し、上記の人間によるallow/deny/無応答も実地確認した。専用のAskUserQuestion応答や全Hook失敗経路まで確認したものではない。

### MVP方針と未確認事項

MVPではGoから公式Claude Code CLIを起動し、PermissionRequest HookとUnix Domain Socketで一回限りの操作承認を親プロセスへ転送する。Agent SDKは導入しない。通常の人間との質問・回答はCLIの対話とstream-jsonによる次ターン入力で行う。

次の事項は未確認であり、このspikeの結果から利用可能とは判断しない。

- `AskUserQuestion`専用の応答経路。通常の会話とstream-jsonの次ターン入力で代替する方針だが、専用応答自体は試していない。
- MCP permission toolの要求schemaとの互換性。
- ARM64実機でのCLI・Hook実行。GoのARM64クロスビルド報告はあるが、実機確認ではない。
- 製品の認可境界。0700/0600のSocketと要求IDは同一UIDプロセス間の強制的な認可にならない。
- キャンセル連動。停止時はaccept済み接続やstdin読み取りを即時キャンセルせず、Socket期限まで最大約12秒待つ場合がある。
- Hook自体の全失敗経路。テストは一部の通信失敗を確認したもので、全起動失敗・異常終了経路を網羅していない。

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
- PR #15（Socket置換前）ではHookが`/dev/tty`を開けずdenyした。Socket置換後のhead `d1657d4f09eacb02e9abc197ff75ed8db48ea697`では、上記の許可・拒否・無応答の3ケースを人間が実地確認し、承認前はすべて対象不在、すべて正常終了した。CLI stream-json入力形式は上記のとおり2.1.330実機で受理を確認した。
- 利用枠イベントは人間による実地観測済み。`claude auth status`だけでは残り利用枠は得られず、本文の値はアカウント状態に依存する。
- 以前のAPI retryで観測したエラー原因は特定できていない。retryカテゴリとHTTP statusはイベントに含まれる場合だけ安全な固定分類で記録し、元のAPI要求や認証情報から原因を推測しない。
- 偽CLI/認証不要テストで正常/失敗result、停止要求後の失敗、exit 130単体、直接SIGINT、SIGTERM、中断result、複数resultのsuccess/failure競合、rate limit情報の欠損/未知形式/不正な型、PermissionRequestのフレーム検証・相関・判断・後片付け、一時設定生成、空白を保つdelta出力を確認した。Claude Code本体でのSocket経由allow/deny/timeoutの実地結果は上記表に記載した。Hook自体の全失敗経路は未確認。
- Linux amd64上でテスト・vetを実行し、Linux amd64/arm64向けにGoバイナリをクロスビルドした。ARM64実機・Claude Code CLIのARM64実行は未確認。

## 検証コードの契約

- Claude Codeをサブプロセスとして起動し、stdoutには本文text deltaだけを書き、stderrに診断情報を出す。
- stream-jsonからsession ID、すべてのresultイベント、retryカテゴリとHTTP status、利用枠イベントを観測する。最後のresultを暫定的な終端候補として扱い、欠損値・HTTP応答なし・未知の利用枠fieldを区別する。resultはturnに紐づけないため、到着順だけで複数resultを相関できない。
- `-resume` はCLIの `--resume SESSION_ID` に対応する。`-interrupt-after` はSIGINT、`-kill-after` は強制終了を送り、後者は意図的に非ゼロ終了する。
- `dontAsk` は確認が必要な要求を拒否する。設定ルールや読み取り専用操作は許可される場合があり、OS隔離の代替にはならない。
- `-stream-input` はstdinをCLIへ転送し、`--input-format stream-json` を指定する。
- `-permission-hook-test`は短命の一時設定にcommand型`PreToolUse` / `PermissionRequest` Hookを登録する。PreToolUseは固定コマンド以外をdenyし、PermissionRequestは要求ID付きUnix Socketで親から一回のy/n回答を受ける。未応答・不一致・切断・不正要求はdenyする。Hook設定には`onFailure: block`を指定するが、Hook自体の全失敗時に拒否されるかは未確認。許可ルールは保存しない。

Codex App Server検証と共通なのはGoから公式CLIを起動すること、stdout/stderrの分離、セッション識別子と終了状態の観測、タイムアウトとプロセス停止の扱い。Claude Code固有なのは `-p` / stream-jsonイベント形式、`--resume`、権限モード・許可ツール指定、認証/サブスクリプションのCLI状態である。共通アダプター、永続化、承認UIは含めない。

## 公式資料

- [Claude Code CLI reference](https://code.claude.com/docs/en/cli-reference)
- [Claude Code Hooks reference: PreToolUse and PermissionRequest](https://code.claude.com/docs/en/hooks#pretooluse)
- [Claude Code sandboxing](https://code.claude.com/docs/en/sandboxing)
- [Run Claude Code programmatically](https://code.claude.com/docs/en/headless)
- [Configure permissions](https://code.claude.com/docs/en/permissions)
- [Claude Agent SDK](https://docs.anthropic.com/en/docs/claude-code/sdk)
- [Agent SDK permissions](https://code.claude.com/docs/en/agent-sdk/permissions)
- [Agent SDK approvals and user input](https://code.claude.com/docs/en/agent-sdk/user-input)
- [Agent SDK TypeScript reference: SDKUserMessage](https://code.claude.com/docs/en/agent-sdk/typescript#sdkusermessage)

このspikeはGoから公式CLIを起動するMVP方針と、Socket経由の限定的な操作承認を検証する。上記の未確認事項は製品で利用可能と判断する前に別途検証する。
