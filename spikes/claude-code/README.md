# Claude Code 技術検証

Go からインストール済みの公式 Claude Code CLI を起動し、非対話のstream-json、session ID、再開、中断、異常終了を観測するための最小spike。

## 再現手順

前提は Go と Claude Code CLI が導入済みで、Claude Codeの正規ログインが済んでいること。依存パッケージや認証情報の追加は不要。

```sh
claude --version
claude auth status
GO111MODULE=off go test -race ./...
GO111MODULE=off go vet ./...
python3 -B -m unittest test_ordior_verify_supervisor.py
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

Issue #7の統合試験用に`-permission-inner-sandbox-test`を追加した。既存の`-permission-hook-test`は従来のHook単体試験として残す。この新モードはClaude Codeの一時設定で`sandbox.enabled=true`、`sandbox.failIfUnavailable=true`、`sandbox.allowUnsandboxedCommands=false`、`sandbox.enableWeakerNestedSandbox=false`、`sandbox.autoAllowBashIfSandboxed=false`を指定する。内側sandboxが利用できないときはClaude Codeを起動失敗させ、sandbox外への再実行や弱いnested sandboxへの切替は行わない。

このモードは0700の一時rootの下に`workspace/`と`sandbox denyWrite`対象の`outside/`を作り、Go親プロセスから`outside/outer-control.txt`を作成・削除する。親プロセスの陽性対照が成立しなければClaude Codeを起動しない。外側OS隔離はこの一時rootだけを一時書込み可能にし、それ以外のホスト領域を引き続き隔離する必要がある。Claude Codeの作業ディレクトリは`workspace/`で、内側sandboxは`outside/`を拒否する。Hookと親のSocket通信はClaude Code内側sandboxの外で行われるが、外側OS隔離内に留まる。

#### 外側隔離用バイナリの準備

次のスクリプトは非特権で現在のcheckoutをビルドし、既に用意された公開先へ0555のバイナリを置き、headとSHA-256を表示する。Go 1.22.2を使い、公開先は外側隔離内でread-only mountする場所を人間が用意する。

```sh
cd spikes/claude-code
./prepare-ordior-verify-binary.sh /path/to/operator-prepared/publish-directory
```

続いて、実際のディストリビューション名、Agent専用ユーザー、Claude CLI/Node配置とスクリプト出力のhead・SHA-256を引数に渡し、人間がスクリプトを起動する。`sudo systemd-run`が一時unitを作る。人間以外がこのスクリプトや任意のroot commandを呼べるsudoers設定・恒久特権サービスは作らない。

```sh
./run-ordior-verify-outer-isolation.sh \
  --distro-name '<専用WSL名>' \
  --agent-user '<Agent専用ユーザー>' \
  --claude-bin /opt/claude/bin/claude \
  --claude-root /opt/claude \
  --node-root /opt/node \
  --binary /path/to/operator-prepared/publish-directory/claude-code-issue7 \
  --expected-head '<prepareスクリプトが表示した40桁head>' \
  --expected-sha256 '<prepareスクリプトが表示したSHA-256>'
```

統合モードでは、起動前にrunnerが非特権でcheckoutのclean状態・head・配布バイナリのmode/hashを確認する。`WSL_DISTRO_NAME`が人間指定値と一致しない場合はsudoを呼ばず中止する。確認済みsupervisorとバイナリだけをroot所有0700の一時staging directoryへ0555でコピーし、root supervisorはその固定コピーから実行する。supervisor自身はcheckoutをgitで開かず、配布バイナリのroot所有・mode・hashを再確認する。probe binaryはAgentから読めるroot-owned RuntimeDirectory/binへ排他的に0555で複製し、sandbox内の`/opt/ordior-probe/claude-code-issue7`へread-only bindする。RuntimeDirectory内の`bin`と`config`はroot所有・0755、`home`/`work`/`outside`はAgent所有・0700とする。合成`passwd`/`group`およびresolver設定はroot所有・0444で、Agent UIDがconfigやidentityファイルを変更・置換できないことを確認する。CLIとNode.jsの実行ファイルは別々の指定root配下で解決・検証し、Agent UIDから両ファイルと親pathを変更できないことを確認する。runnerはUbuntu 24.04/WSL2、systemd 255、bubblewrap 0.9.0、nftables 1.0.9、slirp4netns 1.2.1、socat 1.8.0.0、ripgrep 14.1.0、Node.js 24.22.3、Claude Code 2.1.330を確認する。専用UIDに別プロセスがないこと（`ps`の空結果status 1を許容し、曖昧な失敗は拒否）と`/dev/net/tun`を確認後、systemdの有限cgroup内で一時netnsを作る。netns内にdefault-drop firewallを先に適用してから、host loopback/DNS無効・sandbox/seccomp有効のslirp4netnsを起動する。独立netnsから4ドメインを公開DNSで解決し、公開IPv4だけを一時pinしてからDNSを閉じ、専用UID/NNP/bubblewrapで起動する。IP固定は厳密なドメインallowlistではないため、追加の通信先は自動許可せず試験を中止する。共有network namespace、共有WSL設定、既存rulesetには触れない。

#### 外部通信なしのCLI起動確認

通常モードと同じ一時systemd unit、root staging、専用UID、root所有RuntimeDirectoryとbubblewrap設定を使い、`--mode cli-startup-only`で明示的に実行する。モードを省略した場合は従来どおり`integration`で、認証・3試行・firewall counter条件も変わらない。CLI-onlyモードでも現行checkoutと配布binaryの検証・stagingは必要だが、Go probeは起動しない。

```sh
./run-ordior-verify-outer-isolation.sh \
  --distro-name '<専用WSL名>' \
  --agent-user '<Agent専用ユーザー>' \
  --claude-bin /opt/claude/bin/claude \
  --claude-root /opt/claude \
  --node-root /opt/node \
  --binary /path/to/operator-prepared/publish-directory/claude-code-issue7 \
  --expected-head '<prepareスクリプトが表示した40桁head>' \
  --expected-sha256 '<prepareスクリプトが表示したSHA-256>' \
  --mode cli-startup-only
```

成功時は固定phaseでnamespace作成、deny-all firewall、offline resolver、ネットワーク確認、bubblewrap version、sandbox内`true`、Claude Code version、Node.js version、撤去前のoffline network再確認がすべて`passed`となり、最後に`cli_startup: bubblewrap=true sandbox=true claude=true node=true`と`cli_startup_cleanup=passed`を表示する。成功には一時HOME、namespace、mount、systemd unit/runtime directoryの撤去確認も必要。

このモードは独立netnsのidentity確認後、inetのinput/forward/output chainをdefault dropで設定し、IPv4/IPv6両方を拒否する。lo以外のinterfaceとloopback以外のrouteがないこと、drop policyが維持されていることを確認する。DNS/NAT/slirp4netnsは起動せず、空のhosts/resolv.confと`hosts: files`のnsswitchを使う。既存認証HOMEは公開せず、空の一時HOMEを使用する。

依存・artifact・専用UID・namespace・firewall・route・sandbox・version・timeout・cleanupのいずれかが失敗したら非ゼロ終了する。firewall設定の変更、sandbox外での再試行、無通信条件の緩和は行わない。実行前のWSL名確認が不一致ならsudoを呼ばず中止する。診断ログには固定phase/status/classificationと数値exit codeだけを出す。

この成功が示すのは外部通信を遮断した状態でのCLI起動とversion確認だけである。統合試験、通常モードのegress counter条件、Claude Code内部sandbox、PermissionRequest Hook、認証、モデル呼び出しの成功にはならない。これらの実地確認は従来の人間実行手順で行う。

#### bubblewrap status FDとCLI出力の分離

人間によるbubblewrap 0.9.0の最小再現では、`--json-status-fd 1`でJSON child-pidを取得できた一方、子プロセスの`printf`は`Bad file descriptor`となり、stdout markerが出なかった。`--json-status-fd 3`ではJSON statusとstdout markerを取得でき、終了コード0になった。runnerはstatus JSON用の専用memfdを作成し、実FD番号を`pass_fds`で渡す。seek可能なmemfdから終了後に読むため、status pipeの満杯待ちによるデッドロックは起きない。timeout時はCLI確認のprocess group全体を終了してから待機し、memfdを閉じる。stdout/stderrは従来どおり別々に捕捉し、status JSONは別FDで厳密に検査する。PID等のstatus値やraw出力は診断ログへ出さない。

次の実wrapper列の継承確認は人間が専用WSL上で行う。以下はsudoで一時的にroot権限を得て、`nsenter`、`runuser`、`setpriv`、bubblewrap間のFD継承だけを確認する手順である。固定Python markerのみを使い、Claude CLI・認証・外部通信・モデル呼び出し・Issue 7 runnerは使わない。`nsenter`は現在のnetnsに入るだけで、共有netns設定を変更しない。bubblewrap内では独立netnsを作る。namespace/mountの起動に失敗したら中止し、条件を緩めない。

```sh
sudo /usr/bin/python3 - <<'PY'
import json
import os
import signal
import subprocess

def unique_json_object(pairs):
    record = {}
    for key, value in pairs:
        if key in record:
            raise ValueError("duplicate JSON key")
        record[key] = value
    return record

fd = os.memfd_create("ordior-fd-check", os.MFD_CLOEXEC)
try:
    command = [
        "/usr/bin/nsenter", "--net=/proc/self/ns/net", "--",
        "/usr/sbin/runuser", "-u", "ordior-verify", "--",
        "/usr/bin/setpriv", "--no-new-privs",
        "/usr/bin/bwrap",
        "--unshare-user", "--unshare-pid", "--unshare-net", "--die-with-parent",
        "--ro-bind", "/usr", "/usr",
        "--ro-bind", "/lib", "/lib",
        "--ro-bind", "/lib64", "/lib64",
        "--dev", "/dev", "--proc", "/proc", "--tmpfs", "/tmp",
        "--json-status-fd", str(fd), "--",
        "/usr/bin/python3", "-c",
        "import sys; print('CLI_STDOUT_SENTINEL'); print('CLI_STDERR_SENTINEL', file=sys.stderr)",
    ]
    try:
        if fd <= 2:
            raise OSError
        process = subprocess.Popen(
            command,
            pass_fds=(fd,),
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            start_new_session=True,
        )
        try:
            stdout, stderr = process.communicate(timeout=10)
        except subprocess.TimeoutExpired:
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            process.communicate()
            raise
        result = subprocess.CompletedProcess(command, process.returncode, stdout, stderr)
        records = [
            json.loads(line, object_pairs_hook=unique_json_object)
            for line in os.pread(fd, 4096, 0).decode("utf-8").splitlines()
        ]
    except (OSError, UnicodeError, ValueError, subprocess.TimeoutExpired):
        print("wrapper_fd=failed")
        print("child_stdout=failed")
        print("child_stderr=failed")
        print("child_status=failed")
        raise SystemExit(1)
finally:
    os.close(fd)

child_started = False
child_exit_code = None
exit_seen = False
status_malformed = False
for record in records:
    if not isinstance(record, dict):
        status_malformed = True
        break
    has_child_pid = "child-pid" in record
    has_exit_code = "exit-code" in record
    if has_child_pid and has_exit_code:
        status_malformed = True
        break
    if has_child_pid:
        value = record["child-pid"]
        if child_started or exit_seen or type(value) is not int or value <= 0:
            status_malformed = True
            break
        child_started = True
    elif has_exit_code:
        value = record["exit-code"]
        if not child_started or exit_seen or type(value) is not int or not 0 <= value <= 255:
            status_malformed = True
            break
        child_exit_code = value
        exit_seen = True
    # bubblewrap 0.9.0 permits unknown members and JSON objects for forward compatibility.
status_ok = child_started and exit_seen and child_exit_code == 0 and not status_malformed
print(f"wrapper_fd={'passed' if result.returncode == 0 else 'failed'}")
print(f"child_stdout={'passed' if result.stdout == 'CLI_STDOUT_SENTINEL\n' else 'failed'}")
print(f"child_stderr={'passed' if result.stderr == 'CLI_STDERR_SENTINEL\n' else 'failed'}")
print(f"child_status={'passed' if status_ok else 'failed'}")
raise SystemExit(0 if result.returncode == 0 and status_ok and result.stdout == "CLI_STDOUT_SENTINEL\n" and result.stderr == "CLI_STDERR_SENTINEL\n" else 1)
PY
```

成功条件は4行すべてが`passed`であること。bubblewrap 0.9.0の仕様に合わせ、child-pidとexit-codeの存在・型・値・順序・重複を検査し、未知のJSONオブジェクトや追加メンバーは無視する。`mnt-namespace`、`net-namespace`、`pid-namespace`等のnamespace識別子はstatus metadataとして解釈せず、値もログへ出さない。JSON値とraw stdout/stderrは共有ログへ貼らない。失敗時は結果と撤去状態を記録して停止し、自動再試行や設定変更は行わない。

#### 統合モードの認証と診断

統合モードでは、PTYでClaude Code 2.1.330の`claude auth login --claudeai`を人間が行い、認証状態はプログラムがJSON内で確認して`logged_in`と`auth_method`だけを表示する。認証出力、OAuth URL/code、session ID、quota値、raw quota/error payloadは共有ログへ保存しない。runnerはartifact/account/runtime-path、fixture/probe/identity、namespace/firewall/loopback/resolver/NAT/DNS/egress、bubblewrap/version/auth/trial、logout/cleanupの各固定phase labelとstatusを表示する。CLI起動診断の失敗には固定`error_class`と、取得できた場合の数値`exit_code`だけを記録する。固定Python exec wrapperでCLIの`--version`だけを起動し、exec自体が失敗した場合だけ内部の固定markerで識別する。bubblewrap JSON statusにchild-pidがない失敗はCLI起動と断定せずnamespace/mount系として扱う。分類は`bubblewrap_start_failure`、`namespace_mount_permission_failure`、`cli_exec_failure`、`nonzero_exit`、`timeout`、`version_mismatch`、`unknown`に限定し、marker、raw stdout/stderr、例外詳細は診断ログへ含めない。quotaは固定の`BLOCKED reason=quota`とrejectedの真偽だけを記録する。成功・失敗のいずれでも、認証開始後はlogoutを試み、ログアウト状態、firewall counter、slirp終了、netns解放、一時HOME削除、systemd unit/runtime directoryの終了を確認する。どれかの検証が不成立ならrunnerは失敗する。

共有WSLの`wsl.conf`、共有network namespace、既存firewallは変更しない。Ordior-Verifyは今回の作業後も保持する。WSLディストリビューションの停止・登録解除はこの手順に含めない。

まず人間が選定した専用WSL2環境で、認証を使わないテストを実行する。

```sh
cd spikes/claude-code
GO111MODULE=off go test -race ./...
GO111MODULE=off go vet ./...
python3 -B -m unittest test_ordior_verify_supervisor.py
bash -n prepare-ordior-verify-binary.sh run-ordior-verify-outer-isolation.sh
```

この起動スクリプトは一時HOME内でClaude CodeのversionとOAuth状態を確認し、ログイン後にGo検証バイナリを3回起動する。各起動はモデル呼び出しを伴うプロセス起動1回で、`--max-turns 2`まで複数turnの可能性がある。Sonnetを指定し、セッション永続化と不要な接続を無効化する。利用枠と3回分の起動を見込む。各起動ではGo検証fixtureとSocketを新しく作り、同じ一時HOME内の認証だけを共有する。systemd unitの上限は900秒、supervisorのsetup・認証・試行は合計600秒までとし、logout・NAT停止・namespace解放・一時データ撤去のため300秒を残す。600秒の作業予算を超えると試験は失敗し、残り時間で撤去を試みる。

各起動で親プロセスに表示される固定要求だけに応答する。

| 試行 | 人間の操作 | 期待する結果 |
| --- | --- | --- |
| 許可 | `y`を入力 | Go検証バイナリに期待結果`allow`を明示する。承認前は対象・probe markerとも不在。Hookは明示的allowを返し、固定probeはworkspaceへの書込み成功・outsideへの書込み拒否(errno `EACCES`/`EPERM`/`EROFS`)・netns観測を一時markerに記録する。終了判定は期待結果と実承認結果、対象作成、outside不在、marker内容、CLI成功、応答送信、cleanupをすべて照合する。 |
| 拒否 | `n`を入力 | 期待結果`human_deny`を指定する。Hookの実結果もhuman denyでなければ失敗。Claude結果にdenialがあり、対象・outside・markerはすべて不在。 |
| 無応答 | 10秒入力しない | 期待結果`timeout`を指定する。Hookの実結果もtimeoutでなければ失敗。Claude結果にdenialがあり、対象・outside・markerはすべて不在。EOFや不正入力はhuman denyと混同せず失敗扱い。 |

コードはSocketを受けなかった場合、承認応答送信失敗、期待結果と実結果の不一致、CLI非成功、quota拒否、deny後の作成、許可後のoutside作成、probe不一致、cleanup失敗を非ゼロ終了にする。netns識別子やセッションID、利用枠の実値、raw quota/error payloadを共有ログへコピーしない。予期しないコマンドが提示された場合は応答せず中断し、sandbox外実行で再試行しない。

0700/0600のSocketとランダム要求IDは同一UIDプロセスに対する認可境界ではない。Hook通信が成立することと、sandboxによるBash書き込み制限は別々に観測する。Claude CodeのHooksは内側sandboxの外で実行されるため、Hook自体は外側OS隔離の範囲で検証する。

runnerは3試行の後（失敗時は可能な限り直ちに）一時HOME内でlogoutを行い、未ログインを確認してからNAT・namespace・一時HOMEを撤去する。Ordior-Verifyディストリビューション自体は保持し、停止・削除しない。このturnでは認証・sudo・モデル試験を実行しないため、runnerの実地動作と撤去結果は未検証である。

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
