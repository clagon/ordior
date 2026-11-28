# 専用WSL2での実測結果（Issue #7）

2026-11-28に人間が専用WSL2 Ubuntuで行った検証の報告を記録する。ここにある実測は報告者の観測であり、この文書の作成者やレビュー担当が再実行・独立確認した結果ではない。Issue #7の報告に含まれない出力や成功条件は補わない。

## 対象と環境

- Ubuntu 24.04.5 LTS、Linux 6.18.58.1-microsoft-standard-WSL2、x86_64。PID 1はsystemd、`is-system-running` は `running`、cgroup filesystemはcgroup2fs。
- `unshare --user --map-root-user true` はexit 0。これはuser namespaceの作成確認であり、WSL2全体や他の隔離境界の証明ではない。
- `wsl.conf` は `systemd=true`、自動mount無効、`mountFsTab=false`、interop無効、Windows PATH追加無効。設定値の確認報告はあるが、`findmnt` の出力は共有されていない。
- 報告されたツール: bubblewrap 0.9.0、Go 1.22.2 linux/amd64、gh 2.45.0、ripgrep 14.1.0、nftables 1.0.9、Node.js v24.22.3、Codex CLI 0.172.0、Claude Code 2.1.330。Node.jsと両CLIは検証用 `/opt` 以下にあり、専用ユーザーから実行できることを確認。systemdとGitのバージョンは未報告。
- 管理者とは別の非ログインsystem user/group、専用のhome/work/cache/outside fixtureを使った。既存認証HOME、実秘密、既存サービスは使っていない。fixtureは後続検証用に保持され、完全撤去は未検証。
- `nftables.service` は導入前にmaskし、共有network namespaceや既存firewallへルールを適用していない。専用WSL2を独立VM相当の境界とは扱わない。

ホスト名、実UID/PID、unit名、invocation ID、namespace ID、portなどの環境固有値は記録しない。報告にはそれらの具体値があったが、再現には必要ない。

## 結果

すべての項目は人間の報告に基づく。PASSは記載した合成試験の範囲に限る。

| 項目 | 判定 | 観測された範囲 |
| --- | --- | --- |
| bubblewrap mount view | PASS | 非特権user/PID namespace、限定runtime mount、`/bin/sh` の `id` と `ls /`。通常のhost HOMEと`/mnt`は隔離viewに見えなかった。 |
| systemd service内のファイル・開発操作 | PASS（限定） | 専用UID serviceとbubblewrapの組合せでwork/HOME/cache/tmpへの書込み、合成外部secretとsymlink先の不可視、環境sentinel消失、標準ライブラリだけのGo build/実行、合成repoのlocal Git commit、`gh --version`、unit exit 0。 |
| systemdによる子孫回収 | PASS（限定） | 同一unit cgroup内のworker/child/grandchildを観測後、名前指定のunit stop。unitのnot-found/inactive/deadとcgroup.events path消失を報告。試験にbubblewrapは含まれない。 |
| PrivateNetwork基礎 | PASS（限定） | 専用system serviceでhostと異なるnetns、loのみ、IPv4 route出力なし、`nft list tables` 成功。これは外部通信やfirewall制限の実証ではない。 |
| UID firewall対応 | PASS（IPv4 loopbackのみ） | 隔離network namespace内の合成TCP endpointに対し、専用UID直接とbubblewrap経由で接続拒否（ECONNREFUSED）、root事後対照成功、counter 2 packet、unit exit 0。共有namespaceへの変更なし。 |
| Codex/Claude CLI初期化 | PASS（認証なし） | 専用HOME、PrivateNetworkのserviceとbubblewrap内でversion/help。Codex App Server stdio JSON-RPC initialize/result/initialized、stdin EOF後の正常終了。 |
| Codex内側sandbox | PASS（debug commandのみ） | 修正版 `codex sandbox -c ... -- /bin/sh ...` でwork書込み成功、別tmpfsのoutside書込み拒否、外側で状態確認、exit 0。 |
| 合成承認socket | PASS（path/socket通信のみ） | 合成root serverの承認socketだけをbubblewrap viewへ公開し、接続とmarker受信。非公開socketの元pathは不可視で、隔離外の事後対照は成功。 |
| Codex内側sandboxの初回起動 | FAIL（試行コマンド） | `codex sandbox linux --help` は `linux` を実行コマンドとして扱い、execvp ENOENT / exit 101。これは内側sandboxの制限結果ではない。 |

### 実測の境界と未実施

- systemdによる回収では、SIGKILL送信の記録、各PID/start-timeの事後確認、親単独異常終了、backend異常終了、cgroup移動は未実施。報告されたunit状態とcgroup path消失を、これらの条件での保証へ広げない。
- ファイル組合せ試験で、隔離前の外部ファイルread陽性対照の出力は共有されていない。今回の組合せでは外部への書込み拒否を直接試していない。
- 通信試験はIPv4 TCP loopbackと専用UIDの対応だけ。IPv6、DNS、一般egress、private/LAN/Tailscale、host addressの拒否、許可通信との共存、network namespace消滅後のrule撤去は未実施。
- Codexは認証済みturnなし。Claudeの実Hook/PermissionRequest、Codex App Serverのthread/turn、内側sandboxの通信制限独立性、GitHub remote操作、token handoff、実APIは未実施。
- 合成承認socketはrootの合成serverであり、実backendやClaude Hookではない。socketをread-only bindしても通信内容や同一UIDの要求認可は制限しない。
- ARM64、実運用相当の更新条件、backendから専用system serviceを起動・停止する権限委譲、検証fixtureの完全撤去は未実施。
- 実LAN、Tailscale、Docker、host管理service、実秘密、実socketは探索・接続していない。sudo、パッケージ導入、ユーザー作成、firewall変更、認証変更、実API試行も今回の記録作業では行わない。

## 最小限の再現手順

Issueの報告には完全な実行ログや逐語コマンドが含まれていない。以下は報告された設定・操作を読みやすく並べ直した再現用の要約で、実測時のコマンドそのものではなく、この文書作成時に実行もしていない。特にtransient service、nftables、CLIの引数表記は環境に合わせて管理者が構成した手順の要約である。結果表の詳細な成功条件を再現するには、報告者の未共有ログ・unit設定が別途必要となる。

前提は、専用かつ破棄可能なWSL2ディストリビューション、既に準備済みの専用非ログインUIDと合成fixture、必要なtool配置である。以下は初期化や権限変更の手順ではない。既存ホストへ転用せず、共有WSL2 network namespaceへfirewall ruleを追加しない。

1. **環境を記録する。** Ubuntu release、`uname -a`、`systemctl is-system-running`、`stat -fc %T /sys/fs/cgroup`、`unshare --user --map-root-user true`、各toolのversionを読む。wsl.conf設定を確認する。値を公開記録へ写す場合はhost固有識別子を除く。
2. **bubblewrap単体のfilesystem viewを確認する。** 報告された構成は `--unshare-user --unshare-pid --die-with-parent`、`/usr`・`/lib`・`/lib64` のread-only bind、`/bin` symlink、`/proc`・`/dev`、tmpfs `/tmp`、`--clearenv`、`PATH=/usr/bin:/bin`。この構成で `/bin/sh` 内の `id` と `ls /` を確認する。
3. **combined file/build/git試験を確認する。** 専用User/Groupのtransient system serviceは `Type=exec`、`NoNewPrivileges=yes`、`ProtectSystem=strict`、`ProtectHome=yes`、`KillMode=control-group`、有限のRuntimeMaxSec/TimeoutStopSecを使用。bubblewrapにwork→`/work`、home→`/home/agent`、cache→`/cache` のrw bindとruntime read-only mountを渡し、環境はallowlistで作る。報告値はRuntimeMaxSec=120、Goは `GO111MODULE=off`、`GOPROXY=off`、`GOTOOLCHAIN=local`、`CGO_ENABLED=0`。合成sentinel、外部secretとsymlink fixture、標準ライブラリだけのGo build/run、合成repoのGit init/add/commit、`gh --version`を確認する。
4. **process collectionを確認する。** bubblewrapなしの専用system serviceで、SIGTERMを無視するPython workerから子をforkし、子がsetsid後に孫をforkしてsleepする構成を起動する。同unit cgroup所属を確認し、その名前付きunitだけをsystemdで停止する。報告値はRuntimeMaxSec=60、TimeoutStopSec=5、KillMode=control-group。unit状態とcgroup path消失を読む。PID/PGID宛signalや広域killを使わない。親異常終了等はこの報告では未実施。
5. **UID/network namespaceの合成対照を確認する。** `PrivateNetwork=yes` の隔離unit内でloとnetns分離を確認し、別の検証unit内に合成loopback TCP endpointを起動する。root、専用UID、専用UID+bubblewrapの順に許可対照を取り、隔離netns内だけに新規inet output base chainを置く。報告の拒否ruleは専用UID・127.0.0.1・合成portに限定し、追加後に専用UID経路の拒否とroot事後対照を確認する。counterとunit終了も読む。これは実測報告の再構成であり、共有netnsや既存rulesetへ適用してはならない。
6. **認証なしCLI初期化を確認する。** 専用HOMEの `PrivateNetwork=yes` serviceとbubblewrapでruntime、tool directoryをread-onlyにし、`/tmp` と `/home` をtmpfsにする。Codex/Claudeのversion/helpを確認し、Codex App Serverには `initialize` JSON-RPC、対応するresult、`initialized` notificationを送りstdin EOFで終了する。認証済みturnは開始しない。
7. **Codex sandbox debug commandと合成socketを確認する。** Codex 0.172.0の `codex sandbox --help` を確認してから、報告された `sandbox_mode="workspace-write"` とnetwork_access=falseを設定するdebug sandbox commandを `/work` から起動し、work書込みと `/outside` 拒否を確認する。初回の `codex sandbox linux --help` は失敗した試行として区別する。別試験ではrootの合成AF_UNIX server二つを用意し、片方だけをbubblewrap viewへbindしてmarker受信と非公開path不可視を確認する。実backendやHookを使わない。

### 報告をもとに整理したコマンド例

Issueの報告に実行時の全文はないため、次は構成を示す短い例であり逐語再現ではない。mount source、作業directory、tool path、service propertyは準備した専用fixtureに合わせる必要がある。ここでは実行していない。

```sh
# namespaceとbubblewrap mount viewの形を確認する
unshare --user --map-root-user true
bwrap \
  --unshare-user --unshare-pid --die-with-parent \
  --ro-bind /usr /usr --ro-bind /lib /lib --ro-bind /lib64 /lib64 \
  --symlink usr/bin /bin --proc /proc --dev /dev --tmpfs /tmp \
  --clearenv --setenv PATH /usr/bin:/bin \
  /bin/sh -c 'id; ls /'

# 報告にあるCodex debug sandbox設定の要点
codex sandbox \
  -c 'sandbox_mode="workspace-write"' \
  -c 'sandbox_workspace_write.network_access=false' \
  -- /bin/sh -c 'touch /work/inner-test'
```

二つ目の例は外側service/bubblewrap内に `/work` と `/outside` が用意されている前提で、outside拒否を単独で検査する全文ではない。実測報告はwork書込み成功、outside書込み拒否、外側からの期待状態確認を別々に記載している。systemd回収とUID firewallの手順は専用systemd unit/netnsの作成と権限境界に依存するため、元報告にないunit全文やnftables rulesetを推測して掲載しない。

この再現要約にも特権操作を実行する貼付け可能なunit定義やfirewall rulesetは含めていない。完全な手順・影響・撤去案は候補計画の [COMPOSITION.md](COMPOSITION.md) にあるが、その内容は採用済み構成でも今回実施済み結果でもない。

## 採用候補として残ること

今回の環境では、専用UID・systemd cgroup・限定bubblewrap viewを組み合わせた認証不要のファイル、Go、local Git、gh versionの操作、限定systemd process collection、認証不要のCLI初期化、IPv4 loopback上の専用UID拒否ruleを観測した。Codexの内側sandbox debug commandと合成socket公開も、それぞれ報告された範囲で動作した。

これらはWSL2での合成試験であり、正式な採用判断には足りない。外部通信と必要な開発操作の共存、IPv6/DNS/private/LAN/Tailscaleへの制限、実認証、Claude Hook、親/backend異常時の回収、起動権限委譲、ARM64、完全撤去は残る。候補の構成・管理者準備・撤去時の影響は [COMPOSITION.md](COMPOSITION.md) を参照する。次工程で確認し、採用を決めるまでIssue #7は未完了とする。
