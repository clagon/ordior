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

人間の許可・拒否や `AskUserQuestion` への回答を扱うには、公式Agent SDKの `canUseTool` callbackが候補になる。同callbackは許可待ちの処理を一時停止し、人間の選択をallow/denyとして返せる。会話中に別メッセージを送る用途にはSDKのstreaming inputがある。公式ドキュメントで提供されるSDKはPython/TypeScriptで、Goホストから使う場合は別ランタイムまたはプロセス境界が必要になる。現行CLIの `--permission-prompts none` は人間入力を無効化する。本spikeにSDK依存や入力UIは追加していない。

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
- 以前のGoクライアント実行ではsession ID、`system/init`、`system/status` の後に複数の `system/api_retry` を受け、90秒でタイムアウトした。実行はネットワークが制限されたsandbox内で、CLIは非ゼロ終了し、成功resultとturn完了は得られなかった。この状況は外部通信制限と整合するが、試行時のコードがretry payloadのcategory/statusを記録していないため、ネットワーク、rate limit、server、認証のどれが直接原因か特定できない。
- 認証状態は `loggedIn=true` だったが、それだけでAPI通信成功を保証しない。retryの詳細が保存されていないため、ネットワーク応答なし、rate limit、server overload、認証等を切り分けられない。現行の観測コードは公式stream-jsonの `error` categoryと `error_status` を記録し、category・statusの欠損とHTTP応答なしの `null` を区別する。
- `claude auth status` はログイン方式とプラン種別を示すが、残り利用枠は示さなかった。Claude.aiプランの使用量上限や残量はこのspikeから観測できていない。
- 実APIの完了、別プロセスからの再開、SIGINT中断、異常終了後の再開、コマンド許可/拒否、ユーザー入力は未確認。前回のretry後に再試行すると利用枠を消費する可能性があるため、このレビューサイクルでは実CLIを再実行しない。ネットワーク利用可能な環境で新しいcategory/statusを採取してから継続する。
- 偽CLIを使い、正常result、失敗result、SIGINT終了コード130、result前の強制終了、retry category/statusの出力、空白を含むdeltaのstdout出力を確認した。これはGoラッパーのプロセス処理だけを検証し、Claude Code本体の挙動を示さない。
- Linux amd64上でテスト・vetを実行し、Linux amd64/arm64向けにGoバイナリをクロスビルドした。ARM64実機・Claude Code CLIのARM64実行は未確認。

## 検証コードの契約

- Claude Codeをサブプロセスとして起動し、stdoutには本文text deltaだけを書き、stderrに診断情報を出す。
- stream-jsonからsession ID、result subtype、retryカテゴリとHTTP statusを観測する。欠損値・HTTP応答なしを区別し、JSON不正、timeout、不一致なresult/exit codeを失敗として扱う。
- `-resume` はCLIの `--resume SESSION_ID` に対応する。`-interrupt-after` はSIGINT、`-kill-after` は強制終了を送り、後者は意図的に非ゼロ終了する。
- `dontAsk` は確認が必要な要求を拒否する。設定ルールや読み取り専用操作は許可される場合があり、OS隔離の代替にはならない。

Codex App Server検証と共通なのはGoから公式CLIを起動すること、stdout/stderrの分離、セッション識別子と終了状態の観測、タイムアウトとプロセス停止の扱い。Claude Code固有なのは `-p` / stream-jsonイベント形式、`--resume`、権限モード・許可ツール指定、認証/サブスクリプションのCLI状態である。共通アダプター、永続化、承認UIは含めない。

## 公式資料

- [Claude Code CLI reference](https://code.claude.com/docs/en/cli-reference)
- [Run Claude Code programmatically](https://code.claude.com/docs/en/headless)
- [Claude Agent SDK](https://docs.anthropic.com/en/docs/claude-code/sdk)
- [Agent SDK permissions](https://code.claude.com/docs/en/agent-sdk/permissions)
- [Agent SDK approvals and user input](https://code.claude.com/docs/en/agent-sdk/user-input)

このspikeの差分はGo 450行（テスト162行を含む）、README 69行。レビュー時は `main.go`、`main_test.go`、`README.md` の順に読む。
