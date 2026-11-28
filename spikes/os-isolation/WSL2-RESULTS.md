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

## PR #19以降の追加実測（2026-11-28）

以下はIssue #7に共有された、同じ検証専用WSL2 Ubuntuでの人間による追加観測報告を整理したもの。前節までの記録を実装者やレビュアーが再実行した結果ではない。環境とtoolの詳細は前節を参照し、今回の再計測はしていない。生ログは共有されていないため、ここでは報告にある構成要約・結果・終了状態だけを記録する。合成endpointでの成功を実ネットワークの安全性保証へ広げない。

3種類の通信試験はいずれもrootの一時system service内で、`PrivateNetwork=yes`、`KillMode=control-group`、`TimeoutStopSec=5`、`RuntimeMaxSec=90`（初回）または120秒を使った。ルール適用前に試験serviceのnetnsが共有側と異なり、interfaceがloのみであることを確認し、実ネットワークへのroute追加はしていない。合成endpointはmarkerまたは固定応答を返す。ルール適用前のroot・専用UID・専用UID+bubblewrapの陽性対照、適用後の専用UID直接・bubblewrapの試験とroot事後対照を取り、試験用table削除後にbubblewrap経由で再接続した。共有側firewallは変更していない。

### IPv4・IPv6 TCPの許可拒否対照

`127.0.0.1` と `::1` に、それぞれ許可用・拒否用listenerを用意した。`output` base chainはpriority 0、policy acceptとし、専用UID、宛先、拒否portの組合せに対してTCP reset付きrejectを加えた。

- 適用前は全対照が成功。適用後は専用UID直接とbubblewrapの両方で、IPv4・IPv6それぞれ許可1件と拒否1件を観測し、拒否側は`ECONNREFUSED`。root事後対照はすべて成功した。
- 各拒否counterは2 packets。table削除後はbubblewrap経由の全対照が再び成功し、unitはexit 0。
- 対象は独立netns内のloopback TCP listenerと指定portだけ。外部route、実LAN、実Tailscale、実Internetの通信結果ではない。

### DNS例外の個別対照

外部へ転送しない固定応答の合成`probe.invalid` resolverを使った。指定先は`127.0.0.53:53`と`[::1]:53`。専用UIDのIPv4/IPv6 UDP・TCPを先に許可し、その後に同UIDのloopback TCP reject（TCP reset）を置き、その他のloopbackは`icmpx type port-unreachable`で拒否する構成だった。指定外の`127.0.0.54:53`と、指定IPv4/IPv6宛のport 5300を拒否対象にした。

- 適用前に全宛先のUDP/TCP応答が一致することを確認。初回は指定外IPv4 UDPで`EPERM`となったが、検証側が`ECONNREFUSED`だけを拒否として扱ったためexit 1になった。これはDNS例外が通過した結果ではなく、拒否判定条件が狭かった失敗。
- ルールは変更せず、検証側でUDPに限り`EPERM`も拒否候補として扱って再試験した。適用後、指定DNS 4組は成功し、拒否6組はUDP=`EPERM`／TCP=`ECONNREFUSED`となり、専用UID直接とbubblewrapで一致した。rootの10組はすべて成功した。
- 報告されたaccept counterはfamilyごとにUDP 2、TCP 10。reject counterはUDPがfamily合算6 packets、TCPがfamily合算6 packets。試験table削除後はbubblewrapの10組がすべて成功し、unitはexit 0。
- 指定外IPv6 DNS別アドレス、OSの実resolver、外部DNS、DNS漏えい防止は未試験。これは合成resolverへの個別例外試験であり、宛先アドレス制限と一体化したpolicyではない。

### 宛先アドレス制限の個別対照

同じ種類の独立netnsのloに合成宛先を追加し、IPv4は`/32`、IPv6は`/128 nodad`で設定した。IPv4/IPv6 wildcard TCP listenerは同じportを使い、IPv6はV6ONLY、link-local接続はlo scopeを指定した。許可先は文書用アドレス`192.0.2.10`と`2001:db8::10`。UID限定の宛先集合とTCP protocolでreset付きrejectを構成し、`nft -c`後に適用した。

- 報告上の拒否対象は、IPv4 loopback、RFC1918の3範囲、`100.64/10`、`169.254/16`、合成host `192.0.2.20`（IPv4計7件）、IPv6 loopback `::1`、`fc00::/7`内のULA例とTailscale相当例、link-local、合成host `2001:db8::20`（IPv6計5件）。許可2件を合わせ、計14宛先として集計されている。アドレスは合成試験内で使った分類・例であり、実ネットワークへの試験ではない。
- 適用前はroot・専用UID・bubblewrapで14件すべて成功。適用後は専用UID直接とbubblewrapで許可2件・拒否12件（`ECONNREFUSED`）、rootでは全件成功した。拒否counterはIPv4 14、IPv6 10 packets。table削除後はbubblewrapの全14件が成功し、unitはexit 0。
- これは合成lo上のTCP宛先set試験。DNS例外との統合、実インターフェース・routing、実ホストアドレスの動的管理、IPv4-mapped IPv6、multicast、TCP以外、forward/proxy通信、既存chainとの相互作用は未確認。一般Internet宛を許可してもデータ流出防止やdomain allowlistにはならない。

DNS例外と宛先集合はそれぞれ独立した試験であり、同一rulesetに統合済みの運用policyとして記録しない。実resolverや外部通信、実LAN/Tailscale接続を確認したものでもない。

### Agent main異常終了時の回収

人間の報告では、専用UID/GIDのtransient system serviceに`Type=exec`、`ExitType=main`、`NoNewPrivileges=yes`、`ProtectSystem=strict`、`ProtectHome=yes`、`PrivateNetwork=yes`、`KillMode=control-group`、`SendSIGKILL=yes`、`Restart=no`、`RuntimeMaxSec=30`、`TimeoutStopSec=5`を設定した。Python workerはSIGTERMを無視してforkし、子が`setsid`後にさらにforkする。pipeで孫のreadyを確認し、3プロセスが同じcgroupに属した後、mainが`os._exit(23)`した。

- systemd-runはexit 23、`Result=exit-code`、`ExecMainStatus=23`、`ActiveState=failed`を報告。cgroup pathは消失し、journalにはstop時のSIGTERM timeout後、残存2プロセスにSIGKILLを送った記録があった。明示的なstopなしに約5秒で回収された。
- bubblewrapと実ハーネスは使っていない。失敗unitの`reset-failed`結果は共有されていない。

### 模擬BackendのSIGKILL時の回収

非root管理者ユーザー配下の無害なsleep backend unitと、別専用UIDのagent unitを使った。agentは`BindsTo=backend.service`と`After=backend.service`で依存し、`ExitType=main`、`KillMode=control-group`、`SendSIGKILL=yes`、`Restart=no`。両unitに`RuntimeMaxSec=90`、`TimeoutStopSec=5`を設定した。agent側はSIGTERMを無視する3プロセス（fork、setsid、fork）構成。

- 両unitのactive状態と依存設定を確認後、固有名のbackend unitのmainだけを`SIGKILL`で終了した。明示的なagent stopより前にagent cgroupの消失を確認。backendは`Result=signal`／`ExecMainStatus=9`／failed、agentはtimeout／failedとなり、journalに停止開始、5秒timeout、3プロセスへのSIGKILL、停止の順が記録され、報告全体は`ALL CHECKS PASSED`。
- 終了時に試験unitのみを停止するtrapを使った。実backend再起動や自動再起動競合、DB復旧、実ハーネス、cgroup移動、systemd自体の障害、失敗unitの完全撤去は未試験・未確認。backend停止時にagentも止める案の観測であり、採用決定ではない。

### 固定systemd unitへの限定sudoers委譲

検証専用環境で、backend用の別非ログインsystem user/group、root所有の固定unit（`/run/systemd/system`、0644、sleep 90、実行ユーザーはagent専用UID/GID、`NoNewPrivileges`、`ProtectSystem=strict`、`ProtectHome`、`PrivateNetwork`、`KillMode=control-group`、有限の実行・停止時間、`Restart=no`）、root:root 0440の一時sudoersを作った。既存の同名user/group/file/unitがないことを事前確認した。

- sudoersは`NOPASSWD:NOSETENV`で、完全一致する`/usr/bin/systemctl start <固定unit>`と`stop <固定unit>`の2コマンドに限定。`visudo -cf`と`visudo -c`は成功し、`sudo -n -l`の許可リストに2件のみ表示された。
- 模擬backend UIDから固定unitのstartを実行して成功し、MainPIDのUIDがagent専用UIDと一致した。`sudo -n /usr/bin/true`はpassword requiredで非zero。固定unit以外のstart、unit edit、daemon-reload、systemd-runの`sudo -n -l`照会は非zeroだったが、これら4コマンドを実行して拒否させた試験ではない。agent UIDから固定unit startの権限照会もpassword requiredで非zero。backendが固定unitをstopし、inactiveになった。
- したがって、確認されたのは2コマンドの権限照会、固定unit start/stopの実行、`true`の実行失敗。禁止候補の実コマンド実行拒否や、sudo以外を含む権限昇格防止全般を実証したとは扱わない。

### 撤去確認

人間の報告にあるcleanupは、専用sudoersの削除、固定unitの停止、unit fileと一時sudoers fileの削除、daemon-reload、backend user削除。後続確認で`getent passwd/group`に該当出力がなく、sudoersとunit fileが存在せず、unitが`LoadState=not-found`／`ActiveState=inactive`、残存sudoersの`visudo -c`が成功した。

これは報告された対象の撤去確認である。mktempの一時file全件、全体差分、失敗unitなどすべての残留物を独立監査したものではない。検証用WSLと基本fixtureは保持された。

### 候補構成と残余リスク

追加報告を踏まえた検討候補は、backendとは別の非特権専用UID、限定mountのbubblewrap、systemd service/cgroupによる寿命管理、専用UIDに限る通信制限、固定unitのstart/stopだけを許すsudoers委譲。Agent mainと模擬Backend異常終了の回収も、記載したsystemd条件下で候補を支える観測となった。これは実運用構成の採用決定ではない。

- IPv4/IPv6、DNS例外、宛先集合は独立した合成loopback試験。これらを合わせたpolicy、実運用ネットワークでの安全性、必要な外部通信と認証・更新の成立は未確認。
- 追加試験では、固定ExecStart unitに対するstart/stopだけのsudoers設定、模擬backend UIDからの固定unit start/stopを確認した。任意の`systemd-run`や包括的polkit権限は候補に含めない。実backend UIDでの互換性、sudo以外の権限経路、root所有unit/launcherと動的実行情報の安全な受け渡し、書換可能なunit/実行ファイルの排除、同時実行・再起動競合、BindsTo統合は未確認。Backendの`NoNewPrivileges`とsudoの互換性も未確認。
- 失敗unitのreset・完全撤去、実backend・実ハーネスとの併用、Claude Hook/内側sandbox、認証済みCodex/Claude/git/gh、ARM64、実LAN/Tailscale/Internet、既存chainとの相互作用はこの追補では実証されていない。
- 合成対照は境界条件を調べた技術検証であり、データ流出防止、一般的なエージェントsandbox安全性、ホスト全体や本番運用の安全性を保証しない。実測から採用を判断するのは人間であり、Issue #7はOpenのままとする。

この追補の作成・レビューでは、報告されたコマンドの再実行、sudo、認証、実API、ホスト設定変更、検証環境への変更を行っていない。確認したのは文書差分と静的整合性だけである。
