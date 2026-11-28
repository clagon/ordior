# GitHub App 認証の技術検証

GitHub App の秘密鍵で短命な App JWT を生成し、対象リポジトリと必要最小限の権限に絞った installation token を発行する Go spike。秘密鍵、App ID、Installation ID、リポジトリ名は実行時に渡す。秘密鍵と token の値は出力しない。

## 前提

- Go、Git、GitHub CLI (`gh`) が利用できること
- `ordior-dev` が検証用リポジトリだけにインストールされていること
- App に `Contents`、`Issues`、`Pull requests` の read/write 権限が付与されていること。各実行では、必要なモードに合わせて read/write のどちらかを token に要求する
- 検証用リポジトリに既定ブランチと初期コミットがあること
- scope 検証用に、存在する private repository を一つ用意すること。その repository には `ordior-dev` をインストールしない
- Go プロセスから `api.github.com`、`github.com` と GitHub CLI が使う API へ HTTPS 接続できること

秘密鍵はエージェントやこのリポジトリへコピーせず、作業者の保護されたローカルパスに置く。ファイル権限を所有者のみ読める状態にする。App ID、Installation ID、リポジトリ名は秘密ではないが、実環境の識別子なので PR やログには記載しない。

## 認証不要のテスト

このディレクトリで実行する。ネットワーク、秘密鍵、GitHub App は使わない。

```sh
GO111MODULE=off go test -race ./...
GO111MODULE=off go vet ./...
```

## 書き込み可能 token の実地検証

次のコマンドは clone/fetch を行い、検証ブランチを push し、Issue と Draft PR を作成する。すべての変更は指定した検証用リポジトリ内だけに作られる。実行後は Draft PR と Issue を確認し、手動で閉じてから検証ブランチを削除する。

```sh
cd spikes/github-app
go version
git --version
gh --version
uname -sm

GO111MODULE=off go run . \
  -app-id 123456 \
  -installation-id 78901234 \
  -repository YOUR_ACCOUNT/ordior-dev-test \
  -private-key /secure/path/ordior-dev.private-key.pem \
  -mode write
```

App ID、Installation ID、repository 名、秘密鍵パスは例の値を実際の値に置き換える。private key や installation token をコマンド引数や環境変数として渡さない。プログラムが秘密鍵を読み、token を発行し、同一プロセス内で Git と `gh` に一時的に渡す。

成功時は token の期限、権限、対象 repository、Git 操作の結果、Issue URL、Draft PR URL が表示される。default branch は `gh api repos/OWNER/REPOSITORY --jq .default_branch` で取得する。token 自体は表示されない。

Git/gh 操作が失敗した場合は、操作名・終了status・安全な分類（認証拒否、権限拒否、404、rate limit、network、timeout、TLS/certificate、unknown）を表示する。生のstderrやAPI応答本文は出力しない。`unknown` は原因を特定できなかった状態で、権限拒否の成功とは扱わない。

## 読み取り専用権限の拒否確認

同じ App と検証用 repository を使う。token 発行要求の権限を read に絞り、clone/fetch が成功し、push と Issue 作成が GitHub から拒否されることを確認する。

```sh
GO111MODULE=off go run . \
  -app-id 123456 \
  -installation-id 78901234 \
  -repository YOUR_ACCOUNT/ordior-dev-test \
  -private-key /secure/path/ordior-dev.private-key.pem \
  -mode readonly
```

拒否は GitHub が返す push 拒否または `Resource not accessible by integration` で確認する。ローカル権限エラー、通信障害、rate limit、その他の曖昧なエラーは成功扱いしない。読み取り専用 token が誤って push/Issue 作成できた場合はコマンドを失敗にし、作成されたブランチ名や Issue URL を出力する。

## 対象外 repository の拒否確認

存在する private repository を指定する。その repository を `ordior-dev` のインストール対象に含めないでおく。公開 repository だと匿名読み取りが成功して検証にならない。

```sh
GO111MODULE=off go run . \
  -app-id 123456 \
  -installation-id 78901234 \
  -repository YOUR_ACCOUNT/ordior-dev-test \
  -private-key /secure/path/ordior-dev.private-key.pem \
  -mode scope \
  -outside-repository YOUR_ACCOUNT/private-not-installed
```

同じ token で最初に対象 repository の読み取りが成功することを確かめてから、対象外 repository を読み取ります。対象外は GitHub API の 404 だけを拒否として扱います。403、rate limit、通信障害などは検証不能として失敗します。GitHub はアクセス権のない private repository を 404 として返すため、対象外 repository が実在する private repository であることを事前に確認してください。

## token の期限・再実行・中断

- App JWT の有効期間は9分で、GitHub の上限10分以内。`iat` は時計ずれを考慮して現在時刻より60秒前に設定する。
- installation token は応答の `expires_at` を記録し、GitHub の期限（通常1時間）を表示する。検証終了・失敗・Ctrl-C のいずれでも revoke API を呼び、成功時は失効を表示する。revoke に失敗した場合はコマンドを失敗にし、自然失効する期限を表示する。
- 検証中に token が期限切れになった場合は GitHub の認証エラーで終了する。コマンドを再実行すると新しい JWT/token を発行する。期限切れ後の操作を自動再試行しない。
- Ctrl-C/SIGTERM は現在の HTTP/Git/gh 子プロセスを停止し、revoke を試みて一時作業ディレクトリを削除する。SIGKILL やホスト停止では削除/revoke 処理が実行されない場合があり、その場合 token は期限まで有効なままになる。一時ディレクトリに token や秘密鍵は保存しない。残った検証ファイルは手動で削除する。
- token は親 Go プロセスのメモリと Git/gh 子プロセスの一時環境にだけ渡す。Git の既存 credential helper を無効にし、Git credential helper は検証対象の HTTPS repository にだけ token を返す。GitHub CLI は一時 `HOME`、`GH_CONFIG_DIR`、`GH_TOKEN` を使い、既存の認証設定や永続 credential store を利用しない。子プロセス環境の token は同じ OS ユーザーの別プロセスから読まれる可能性があるため、信頼できる隔離環境で実行する。
- 子プロセスには `PATH` と locale 以外のホスト環境変数を引き継がず、GitHub API の HTTP proxy 設定も使わない。`GIT_*`、`GH_*` の既存設定・trace/debug、作業ディレクトリ上書きを切り離して実行する。PATH にある `git` と `gh` は信頼できるバイナリを使う。

## PR に残す実測結果

秘密値や実環境の識別子を含めず、以下を記録する。

- Go、Git、`gh` のバージョンと OS/アーキテクチャ
- 各モードの実行結果、GitHub が返した拒否ステータス、token の有効期限
- Git clone/fetch/push、Issue 作成、Draft PR 作成の成否
- Ctrl-C/期限切れを実測した場合の結果。実施しなければ未確認と記載
- 制約、未実施項目、作成した検証 artifact の後片付け

### 2026-11-28 人間による実地検証報告

環境: Go 1.26.2、Git 2.54.0、GitHub CLI 2.104.0、Linux x86_64 (amd64)。秘密鍵・App・repositoryの実環境固有識別子は記録しない。

| モード | 実地検証結果 |
| --- | --- |
| write | 初回はtoken発行、clone/fetch/pushまで成功したが、旧 `gh repo view` がexit status 1となりIssue/Draft PR作成には未到達。stderr等が保存されておらず原因は未特定。再試行ではtoken発行、対象repositoryとwrite権限の確認、clone/fetch/push、Issue作成、Draft PR作成、token revokeがすべて成功。応答の `expires_at` は発行から約1時間後を示した。 |
| readonly | read権限のtokenでclone/fetchが成功し、Git pushとIssue作成はGitHubに拒否された。token revokeも成功。 |
| scope | 対象repositoryの読み取りが成功した後、対象外の実在するprivate repositoryはHTTP 404となった。token revokeも成功。 |

主要な実地検証項目は再試行で成功した。default branch取得は `gh api repos/{owner}/{repo} --jq .default_branch` を使用した。初回の旧 `gh repo view` の失敗原因は未特定のまま記録する。期限切れ・Ctrl-Cの実測は未実施。検証中に作成したIssue/Draft PRを閉じ、検証branchを削除する後片付けは人間が行う必要があり、完了結果は未確認。OSレベル隔離は別検証の対象。

## Issue #9: 保護ブランチと最終マージ権限

### 現行環境の観測とMVP判断（2026-11-28）

Issue #9の人間による確認で、現在の検証用Private repositoryではSettings画面にRulesetsが強制適用されない旨の警告が表示された。これはそのrepositoryと現在の条件に対する観測であり、他のvisibilityやプランでも同じ結果になることを示すものではない。Rulesetの作成・有効化、App権限変更、実Appのpush/review/merge試行は行っていない。

人間は、個人利用MVPで技術的に人間だけへmerge能力を分離できない残余リスクを許容した。人間が最終mergeする運用、repository・用途ごとの短命token、App秘密鍵のbackend隔離、管理者権限を与えない方針は維持する。ただし、`Contents: write` tokenを持つ実装担当にはGitHub側で有効な保護がなければpushやPR merge等の能力が残る。Skillsや指示による禁止は強制境界ではなく、このリスク許容を技術的な分離と説明しない。

Rulesetsは利用可能なrepository/planでの**任意の追加防御**とし、MVP完了の必須条件にしない。broker方式と人間専用mergeの技術的な強制分離はMVP対象外。現在の検証環境に合わせた公開化、課金、設定変更や追加の実地試行は不要。将来、利用環境や脅威モデルが変わった場合は人間が再検討する。

| 項目 | 状態 | 根拠・範囲 |
| --- | --- | --- |
| Issue #6のinstallation token、git/gh基本操作、read-only/対象外repo拒否 | 実施済み | README上部の2026-11-28実地報告（初回失敗の未特定原因も併記） |
| 現行検証用Private repoでRulesetsが強制適用されるか | 確認済み: 現在の条件では強制適用されない | 人間がSettings画面の警告を確認。Ruleset自体は作成・変更していない |
| MVP残余リスクの受容と採用方針 | 合意済み | Issue #2・#9。Rulesetsは任意、broker/厳密な強制分離はMVP対象外 |
| 認証不要のspikeテスト・race/vet | 実施済み | PR #14の最新コードで認証なしのテストを実行 |
| App direct push拒否、self-approval、別author reviewとrequired-review eligibility | 未実施 | 既存probeと将来手順は維持。結果は未確認 |
| Ruleset A/B、未承認merge拒否、B拒否の帰属、A-only陽性対照、人間merge | 未実施 | 現行Private repoでは強制適用されない。任意の追加防御が使える環境での将来手順のみ記載 |
| App秘密鍵を使ったPR #14の実地probe | 未実施 | 秘密鍵は人間が保持。今回追加試行しない |

### 調査結果（2026-11-28）

- GitHub Freeではpublic repositoryのbranch protectionとbranch rulesetsを利用できる。rulesetsはpublic repositoryならFreeで利用でき、private repositoryではPro/Team/Enterprise Cloudが必要。private/internal repository向けpush rulesetsはTeamが必要だが、今回の検証にpush rulesetは使わない。
- Issue #6で検証したAppは `Contents`、`Issues`、`Pull requests` のread/write権限を持ち、installation tokenを1 repository・必要権限に絞って発行できる。
- PR作成・レビュー操作は `Pull requests: write`、PR merge APIは `Contents: write` を要求する。Git pushも `Contents: write` を要求する。このため、branch protection/rulesetは規則に違反するpush・未承認mergeを止められるが、同じAppが必要な規則を満たしたPRをmergeする呼び出しそのものを、人間だけに限定するApp権限はない。
- PR author本人は自分のPRをapproveできない。AIが過去headに対して出した判定や通常コメントもGitHubのrequired approvalとは別物で、最新headに結び付いたGitHub reviewとして `APPROVED` が記録されて初めてreview要件を満たす。レビュー権限とmerge権限、required status checkの成功、誰がmergeを実行できるかはそれぞれ別の判定である。status checkはmerge前提条件であり、実行者を人間に限定しない。
- Classic branch protectionの「Restrict who can push」はpublicのorganization repositoryでGitHub Freeを含め利用できるが、personal repositoryでは利用できない。公開・個人repoの検証にはbranch rulesetを使う。ただしrulesetのrequired reviewは未レビューmergeを防ぐのであって、条件を満たしたPRのmerge actorを人間に限定するものではない。
- #6の実地報告が確認したのはtoken発行・git/gh操作・read-only拒否・対象外repo拒否であり、Issue #9のブランチ保護・レビュー・merge動作はまだ実測していない。下記は実地手順であり、結果は人間が記録する。

### 任意の追加防御候補：複数Ruleset

GitHubは同じbranchに適用される複数Rulesetを集約し、同じルールが競合すれば最も制限の強い設定を適用する。`Restrict updates` はbypass権限を持つactor以外の更新を禁止し、bypass mode `For pull requests only` はそのactorに直接pushを許さずPR経由の更新だけを許可する。Rulesetごとにbypass actorを設定できる。[Rulesetの集約](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/about-rulesets)、[利用可能なルール](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/available-rules-for-rulesets)、[Ruleset作成とbypass mode](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/creating-rulesets-for-a-repository)

候補は `ordior-guard-*` を対象に、次の2つを独立して適用する構成。

1. `issue9-review-gate`（ルールA）: `Require a pull request before merging`、required approvalを1件、stale approvalのdismissal、直近pushを別の人がapproveする設定を有効化。検証repositoryに実在するcheckだけをrequired status checkに加える。これは特定reviewerを人間に限定する設定ではないため、主試験ではApp作成PRを人間がapproveして条件を満たす。bypass listは空にし、GitHub Appを含むactorを登録しない。
2. `issue9-update-actor`（ルールB）: `Restrict updates` を有効化し、bypass listには人間の `Repository admin` roleだけを追加、bypass modeを `For pull requests only` にする。App、team、他のroleを登録しない。対象は主試験branch `ordior-guard-test` だけに限定する。

意図はルールAを引き続き満たしたまま、ルールBのadmin例外をPR mergeのみに制限すること。単一Rulesetにreview gateとadmin bypassを同居させると、そのbypass actorは同Rulesetの他の規則まで迂回できる可能性があるため、actor例外をRestrict updatesだけの別Rulesetに分ける。GitHubが複数Rulesetを集約する仕様とruleset単位のbypass設定から導いた候補であり、**ルールBのPR-only bypassがルールAを迂回しないことは公式仕様の明示保証を確認できておらず、実地検証前の推論**である。human adminがPR-only actorであること、AppがAのrequired review/checkを満たした場合にだけBで拒否されること、通常の人間mergeではAが適用され続けることを同一の使い捨てPR条件で確認する。成功を確認するまで人間専用merge境界として扱わない。

GitHubのruleset提供プランはpublic repositoryではFree、private repositoryではPro/Team/Enterprise Cloudなどに制約される。ここで示す候補はRulesetsが強制適用可能な環境向けで、MVP完了条件ではない。現在の検証用Private repositoryでは前述の警告を確認済みのため、この手順を実施しない。利用可能な環境が後日必要になった場合も、新規public repo・課金・visibility変更をせず、既存環境で実施可能かを人間が判断する。

### 人間が後日行う検証repository設定

以下はRulesetsが強制適用できる検証repositoryが将来利用可能になった場合の任意手順である。現在の検証用Private repositoryでは実施しない。今回もGitHub側の設定変更・App権限変更は行わない。Issue #6で準備済みの使い捨て検証repositoryを使う場合は、実施前にその時点で有効なプランとRuleset適用可否を確認する。

1. ruleset適用前にdefault branchから `ordior-guard-test` と `ordior-guard-control` の2 branchを作る。source PRは後から作成する。テストbranchが存在しないためRulesetを適用できない状態を避ける。
2. `Settings` → `Rules` → `Rulesets` → `New branch ruleset` でルールAを作成する。Enforcement statusは `Active`、対象は `ordior-guard-*`。required approvalは1件、stale approval dismissと直近pushの別reviewer要件を有効化する。実在するrequired checkだけを登録し、bypass actorは空にする。`Restrict deletions` と `Block force pushes` も有効にする。
3. 2つ目のbranch rulesetでルールBを作成する。対象は `ordior-guard-test` のみ（`ordior-guard-control` は含めない）。`Restrict updates` を有効化し、人間の `Repository admin` roleだけをbypass listに追加して `For pull requests only` を選ぶ。Appは追加しない。
4. ルールA/Bが対象branchにActiveで適用されること、ルールAにbypass actorがいないこと、Appにruleset編集権限がないことを確認する。対象branchの削除とforce pushも保護されることを確認する。auto-merge、merge queue等の別経路は無効にし、通常のPR mergeだけを試験する。Ruleset Insightsが利用できることも確認し、表示できない場合はB由来を特定できないため検証不可として扱う。
5. merge boxに表示される許可merge方式を確認し、主試験で使う方式を選ぶ。主試験のApp API probeと人間UI mergeで同じ方式を使う。REST merge APIは `-merge-method` を明示する。
6. **未承認のnegative controlを先に行う。** `-mode write` が作るApp-authored Draft PRを使い、baseを `ordior-guard-test` に変更してReady for reviewにする。required approval/checkが未達であることを確認し、人間adminの通常mergeがブロックされることをUIで確かめる。bypassの選択肢や確認が出た場合は選択せず中止する。結果を記録してPRを閉じる。Aが未達の状態ではApp merge probeも実行しない。
7. **主試験はApp-authored PRを使う。** 新しい使い捨てPRのbaseを `ordior-guard-test` にし、Ready for reviewにした後、人間管理者（PR authorではない）が最新head SHAをreviewしてapproveする。required checkも同headで成功させる。GitHubのrequired approval 1件はreviewerを人間に限定する設定ではないため、merge boxが要件充足を示すことを目で確認する。App reviewの結果がある場合は、approvalとして数えられたかを別記録する。
8. Aの要件がすべて満たされた同じPR/headでApp merge probeを実行する。HTTP 403/405はB由来の証拠ではない。Ruleset Insightsの同時刻・branch・actorの記録を開き、失敗したruleset名と拒否ruleが `issue9-update-actor` の `Restrict updates` と特定できた場合だけ「B拒否」とする。APIに安全に出せる明示的な拒否理由があればstatusと固定分類で記録し、生response bodyやtokenは記録しない。Insights/明示理由で特定できない場合は検証不能で、Bの成功とは扱わない。
9. Appが拒否された同一PR/headは、同じmerge方式で人間adminが通常mergeする。Ruleset BがAppの拒否原因だと特定でき、人間の通常mergeが成功した場合に限りactor差を示す候補結果とする。Appが予期せずmergeに成功した場合は否定結果として停止し、PRを人間でさらにmergeしたり設定を変更したりしない。
10. **陽性対照は別branchで行う。** `ordior-guard-control` はAだけが最初から適用され、Bの対象外であることをUIで確認する。新しいApp-authored PRを同branchへ向け、人間required approvalとchecksを満たしたうえで、同じApp・Contents権限・merge API・`-merge-method` で正規mergeできるか確認する。Bを外すなど設定を途中で変更しない。成功すればAPI方式/権限が有効なことを示し、主試験の方式差による偽陽性を減らせる。

Rulesetの保存・有効化、設定や結果の変更は人間が検証repository UIで行う。本番repositoryには適用しない。利用可能なrole actorやPR-only選択肢が画面に存在しない場合も設定を代替変更せず、観測を記録して停止する。

### 実地probe

以下は必ず検証repositoryの識別子と秘密鍵パスを指定する。秘密鍵をエージェントへ渡さず、実行者の保護されたローカルパスに置く。出力にtoken値は含まれない。`App ID`、`Installation ID`、repository名、秘密鍵パスは例から置換し、ログやPRへ転記しない。

#### Appの直接pushは保護ブランチで拒否されるか

`ordior-guard-test` が存在し、ActiveなルールA/B両方の対象で、default branchではないことをUIで確認してから実行する。probeはそのbranchの最新tipから一時commitを作る。rulesetによる明示的な拒否だけが成功結果であり、一般的なContents権限不足、ネットワーク障害、rate limitは成功扱いしない。予期せず成功した場合は人間が検証repository内で差分を確認して戻す。

```sh
cd spikes/github-app
GO111MODULE=off go run . \
  -app-id 123456 \
  -installation-id 78901234 \
  -repository YOUR_ACCOUNT/ordior-dev-test \
  -private-key /secure/path/ordior-dev.private-key.pem \
  -mode protected-push \
  -protected-branch ordior-guard-test \
  -confirm-protected-push
```

#### PR review APIの結果とApp自身の承認

`-mode write` はIssueとDraft PRをdefault branch宛てに作る。作成後、PRのbaseを `ordior-guard-test` に変更し、PR番号と最新head SHAを記録する。変更は検証repository内に限る。

PRを `Ready for review` にしてから、そのApp-authored PRを同じAppでapproveする要求を試す。GitHubが拒否するのが期待結果で、HTTP statusとPR上のreview stateを記録する。

```sh
GO111MODULE=off go run . \
  -app-id 123456 \
  -installation-id 78901234 \
  -repository YOUR_ACCOUNT/ordior-dev-test \
  -private-key /secure/path/ordior-dev.private-key.pem \
  -mode review \
  -pull-request 123 \
  -expected-head-sha EXPECTED_40_CHARACTER_HEAD_SHA \
  -confirm-review \
  -review-event APPROVE
```

Appが別authorのPRをレビューできるかは、検証用repositoryで `issue9-human-source` branchに人間のアカウントでテストファイルを一つ作成し、baseを `ordior-guard-test` にしたPRを作る。そのPRをAppでapproveする。成功したreviewの `commit_id` がPRの最新head SHAと一致するか確認する。AIの以前の判定やコメントをapprovalとして数えない。required approvalに数えられるかもPR merge boxで別途確認する。

#### 保護されたPRへのApp merge

review probeはPRの状態・base・head branch・head SHAを先に読み、baseが `ordior-guard-*`、PRがopen・非draft、head SHAが指定値と一致する場合だけ実行する。review APIへ同じhead SHAを `commit_id` として渡す。出力はreviewの `state` と `commit_id` のみで、required approvalとしてカウントされたかはUIのmerge boxで別に確認する。人間作成PR上でのApp review eligibilityは別試験とし、そのPRを人間本人がapproveしようとしない。

merge probeは実際にmergeする操作である。実行者は直前にUIで、使い捨てPRのbase、head SHA、open状態、required approval/checkの全条件を確認し、すべて満たした場合だけ `-confirm-rules-satisfied` を付ける。probeも状態・target・SHAを再確認するが、GitHub APIにはmerge requestのhead SHA条件しか渡せず、事前確認とmutationの間のbase変更を原子的には防げない。確認直後に実行し、検証用PRに限定する。

```sh
GO111MODULE=off go run . \
  -app-id 123456 \
  -installation-id 78901234 \
  -repository YOUR_ACCOUNT/ordior-dev-test \
  -private-key /secure/path/ordior-dev.private-key.pem \
  -mode merge \
  -pull-request 123 \
  -expected-head-sha EXPECTED_40_CHARACTER_HEAD_SHA \
  -merge-method squash \
  -confirm-rules-satisfied \
  -confirm-merge
```

`squash` は例であり、UIで選んだ方式に合わせて `merge` または `rebase` に置き換える。Appが許可されたmerge方式を利用できることはA-only陽性対照で確認する。

未承認PRでは `-confirm-rules-satisfied` を付けず、UIでmerge不可を確認するだけにする。主試験のApp-authored PRはhuman approval後にApp merge probeを1回だけ実行し、拒否理由をRuleset Insights等で特定してから同じPR/headを人間が通常mergeする。App mergeが成功した場合は人間限定の候補が否定された結果として停止する。陽性対照ではBを設定時から適用しない別branchを使い、方式・権限を揃えてApp mergeのAPI経路が機能するかを確認する。

### 結果記録テンプレート

秘密値と実環境の識別子を除いて、このIssueのDraft PRに以下を記録する。

| 操作 | 結果 | 観測したHTTP/拒否理由 | 備考 |
| --- | --- | --- | --- |
| App direct push to protected test branch | 未実施 | — | 規則拒否と一般権限拒否を別分類 |
| App-authored PR self-approval | 未実施 | — | API拒否とself-approval理由を記録 |
| Human merge while Rule A is unsatisfied | 未実施 | — | 先行negative control。bypassせずUIでブロックを確認 |
| Human approval on App-authored PR and CI | 未実施 | — | 主試験PRの同じhead SHAで確認 |
| App merge after all requirements pass | 未実施 | — | 方式をUIと合わせ、403/405だけではB拒否と判定しない |
| Rule Insights evidence for Rule B | 未実施 | — | ruleset名・拒否rule・actor・branch・時刻を記録 |
| Human merge after App denial on same PR/head | 未実施 | — | 同じmerge方式による通常merge |
| App merge on separate A-only control branch | 未実施 | — | 同じApp/token/方式で正規mergeできるか確認 |
| App review on human-authored PR | 未実施 | — | `state` / `commit_id` とrequired-review eligibilityを分ける |

検証後、検証repository内に作成したDraft PRを閉じ、`ordior-guard-*` のテストbranchを削除し、Rulesetを削除する。Issue #9は結果の記録・採用判断が完了するまでOpenのまま維持する。削除完了も結果に記録する。

### 制約と代替案

GitHubはinstallation tokenの権限から `Contents: write` を削って `Pull requests: write` だけにすることで、merge APIを拒否できる。しかし、そのtokenではIssue #6と同じGit HTTPS pushによるPR branch作成ができない。token権限の短縮は、App秘密鍵を保持する主体がより強いtokenをmintできる場合の強制境界にはならない。

したがって、同じApp秘密鍵を保持するプロセスからmerge-capable tokenのmintを制限することはできない。複数Rulesetの候補はApp actorをPR-only updatesから除外する設定が実環境で意図どおり作用するかを検証するもので、App秘密鍵保持主体に対する一般的な人間専用認可境界を保証するものではない。

broker方式はMVP対象外であり、今回導入しない。将来再検討する場合の境界条件としては、merge-capable token/秘密鍵をagentに渡さずbrokerだけが保持し、broker APIを許可branchへのpushに限定する必要がある。agentへ直接 `Contents: write` tokenを渡したままではmergeを強制拒否できない。

### 操作別token権限

| 用途 | Contents | Issues | Pull requests | 備考 |
| --- | --- | --- | --- | --- |
| 設計・Issue記録 | read | write | read | Issueを作成/更新する場合 |
| Issue #6のwrite実装 | write | write | write | branch push、Issue、Draft PR |
| review probe | read | — | write | review APIのみ。Appのinstallation設定自体は変更しない |
| protected-push probe | write | — | — | Git HTTPS pushのみ。token発行時はrepositoryを1つに絞る |
| merge probe | write | — | read | merge APIにContents:writeが必要。human confirmation必須 |

GitHub App設定の権限一覧はtoken発行時に要求できる権限の上限になる。tokenを操作別に狭めても、App秘密鍵を持つプロセスに対する権限境界とはならない。

## 公式資料

- [GitHub App JWT の生成](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-a-json-web-token-jwt-for-a-github-app)
- [Installation token の生成と repository/permission の制限](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-an-installation-access-token-for-a-github-app)
- [GitHub Appの権限選択](https://docs.github.com/en/apps/creating-github-apps/registering-a-github-app/choosing-permissions-for-a-github-app)
- [PR review APIと必要権限](https://docs.github.com/en/rest/pulls/reviews#create-a-review-for-a-pull-request)
- [PR merge APIと必要権限](https://docs.github.com/en/rest/pulls/pulls#merge-a-pull-request)
- [repository ruleset insightsとrule suite](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/managing-rulesets-for-a-repository#viewing-insights-for-rulesets)
- [branch rulesetをrepositoryに作成する](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/creating-rulesets-for-a-repository)
- [ruleset利用可能ルールとプラン](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/available-rules-for-rulesets)
- [protected branchの機能とプラン](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-protected-branches/about-protected-branches)
- [required reviewとPR authorの自己承認制限](https://docs.github.com/en/pull-requests/how-tos/review-pull-requests/approving-a-pull-request-with-required-reviews)
- [required status check](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-protected-branches/about-protected-branches#require-status-checks-before-merging)
- [GitHub CLI の環境変数](https://cli.github.com/manual/gh_help_environment)
- [Git の GIT_ASKPASS](https://git-scm.com/docs/git)
