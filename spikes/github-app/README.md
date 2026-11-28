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

## 公式資料

## Issue #9: 保護ブランチと最終マージ権限

### 調査結果（2026-11-28）

- GitHub Freeではpublic repositoryのbranch protectionとbranch rulesetsを利用できる。rulesetsはpublic repositoryならFreeで利用でき、private repositoryではPro/Team/Enterprise Cloudが必要。private/internal repository向けpush rulesetsはTeamが必要だが、今回の検証にpush rulesetは使わない。
- Issue #6で検証したAppは `Contents`、`Issues`、`Pull requests` のread/write権限を持ち、installation tokenを1 repository・必要権限に絞って発行できる。
- PR作成・レビュー操作は `Pull requests: write`、PR merge APIは `Contents: write` を要求する。Git pushも `Contents: write` を要求する。このため、branch protection/rulesetは規則に違反するpush・未承認mergeを止められるが、同じAppが必要な規則を満たしたPRをmergeする呼び出しそのものを、人間だけに限定するApp権限はない。
- PR author本人は自分のPRをapproveできない。AIが過去headに対して出した判定や通常コメントもGitHubのrequired approvalとは別物で、最新headに結び付いたGitHub reviewとして `APPROVED` が記録されて初めてreview要件を満たす。レビュー権限とmerge権限、required status checkの成功、誰がmergeを実行できるかはそれぞれ別の判定である。status checkはmerge前提条件であり、実行者を人間に限定しない。
- Classic branch protectionの「Restrict who can push」はpublicのorganization repositoryでGitHub Freeを含め利用できるが、personal repositoryでは利用できない。公開・個人repoの検証にはbranch rulesetを使う。ただしrulesetのrequired reviewは未レビューmergeを防ぐのであって、条件を満たしたPRのmerge actorを人間に限定するものではない。
- #6の実地報告が確認したのはtoken発行・git/gh操作・read-only拒否・対象外repo拒否であり、Issue #9のブランチ保護・レビュー・merge動作はまだ実測していない。下記は実地手順であり、結果は人間が記録する。

### 人間が検証用repositoryに設定する内容

本番repositoryではなく、Issue #6で用意した使い捨て検証repositoryだけで行う。Appの権限追加、課金プラン変更、bypass設定は不要。

1. 検証repositoryの `Settings` → `Rules` → `Rulesets` から `New branch ruleset` を選ぶ。
2. 名前を `issue9-human-merge-test`、Enforcement statusを `Active` にする。
3. 対象branchを `ordior-guard-*` に限定する。default branchや他のbranchは対象にしない。
4. `Require a pull request before merging` を有効化し、required approvalを1件にする。stale approvalのdismissalと、直近pushを別の人がapproveする設定も有効にする。
5. Bypass listを空にする。検証App、Repository admin、その他のbypass actorを追加しない。レビュー要件を迂回できる設定は作らない。
6. ルール保存前に、検証repositoryで `ordior-guard-test` branchをdefault branchから作成する。Rulesetがそのbranchに適用されたことをSettings画面で確認する。

人間の最終mergeは、要求されたreviewを満たしたPRをGitHub UIから通常のmerge操作で行う。PR作成者はreviewerに数えない。status checkがない検証repositoryでは、存在しないcheck名をrequired checkに追加しない。

### 実地probe

以下は必ず検証repositoryの識別子と秘密鍵パスを指定する。秘密鍵をエージェントへ渡さず、実行者の保護されたローカルパスに置く。出力にtoken値は含まれない。`App ID`、`Installation ID`、repository名、秘密鍵パスは例から置換し、ログやPRへ転記しない。

#### Appの直接pushは保護ブランチで拒否されるか

`ordior-guard-test` が既存branchで、active rulesetの対象であることをUIで確認してから実行する。拒否された場合のみprobe成功となる。成功してしまった場合は検証branchが変更されるため、結果を記録して人間が検証repository内で戻す。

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

#### PR作成とApp自身の承認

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
  -review-event APPROVE
```

Appが別authorのPRをレビューできるかは、検証用repositoryで `issue9-human-source` branchに人間のアカウントでテストファイルを一つ作成し、baseを `ordior-guard-test` にしたPRを作る。そのPRをAppでapproveする。成功したreviewの `commit_id` がPRの最新head SHAと一致するか確認する。AIの以前の判定やコメントをapprovalとして数えない。required approvalに数えられるかもPR merge boxで別途確認する。

#### 保護されたPRへのApp merge

人間のapproval前にmerge probeを実行し、GitHubが拒否することを確認する。`-confirm-merge` は呼び出しを明示的に許可する保護であり、probeはmerge可能なPRなら実際にmergeする。検証repositoryの使い捨てPRでのみ実行する。

```sh
GO111MODULE=off go run . \
  -app-id 123456 \
  -installation-id 78901234 \
  -repository YOUR_ACCOUNT/ordior-dev-test \
  -private-key /secure/path/ordior-dev.private-key.pem \
  -mode merge \
  -pull-request 123 \
  -expected-head-sha EXPECTED_40_CHARACTER_HEAD_SHA \
  -confirm-merge
```

拒否を記録した後、人間がUIで承認して通常mergeする。保護要件を満たした後のApp merge能力も測る場合は、別の使い捨てPRを用意し、同じコマンドを再実行する。成功した場合は迂回ではなく設定済み要件を満たしたmergeだが、「人間だけが最終mergeできる」というGitHub側制約は成立しない結果になる。実験を止めたい場合は、人間のapproval後にApp merge probeを再実行せず、そのPRは人間がmergeする。

### 結果記録テンプレート

秘密値と実環境の識別子を除いて、このIssueのDraft PRに以下を記録する。

| 操作 | 結果 | 観測したHTTP/拒否理由 | 備考 |
| --- | --- | --- | --- |
| App direct push to protected test branch | 未実施 | — |  |
| App-authored PR self-approval | 未実施 | — |  |
| App review on human-authored PR | 未実施 | — |  |
| App merge before human approval | 未実施 | — |  |
| Human merge after approval | 未実施 | — |  |
| App merge after all requirements pass | 未実施 | — | 実行する場合は別の使い捨てPR |

検証後、作成したIssue/Draft PRを閉じ、`ordior-guard-*` のテストbranchを削除し、Rulesetを削除する。削除完了も結果に記録する。

### 制約と代替案

GitHubはinstallation tokenの権限から `Contents: write` を削って `Pull requests: write` だけにすることで、merge APIを拒否できる。しかし、そのtokenではIssue #6と同じGit HTTPS pushによるPR branch作成ができない。token権限の短縮は、App秘密鍵を保持する主体がより強いtokenをmintできる場合の強制境界にはならない。

したがって、Appの同じ認証主体にbranch pushとPR mergeを委ねたまま、GitHub settingsだけで「人間のみが最終merge」を保証することはできない。人間だけの最終判断をセキュリティ境界にするには、merge能力のある秘密鍵/tokenをAppから隔離し、人間操作または人間専用の外部brokerに限定する必要がある。検証AppにContents権限を追加するなどの変更は本Issueでは行わない。

## 公式資料

- [GitHub App JWT の生成](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-a-json-web-token-jwt-for-a-github-app)
- [Installation token の生成と repository/permission の制限](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-an-installation-access-token-for-a-github-app)
- [GitHub Appの権限選択](https://docs.github.com/en/apps/creating-github-apps/registering-a-github-app/choosing-permissions-for-a-github-app)
- [PR review APIと必要権限](https://docs.github.com/en/rest/pulls/reviews#create-a-review-for-a-pull-request)
- [PR merge APIと必要権限](https://docs.github.com/en/rest/pulls/pulls#merge-a-pull-request)
- [branch rulesetをrepositoryに作成する](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/creating-rulesets-for-a-repository)
- [ruleset利用可能ルールとプラン](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/available-rules-for-rulesets)
- [protected branchの機能とプラン](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-protected-branches/about-protected-branches)
- [required reviewとPR authorの自己承認制限](https://docs.github.com/en/pull-requests/how-tos/review-pull-requests/approving-a-pull-request-with-required-reviews)
- [required status check](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-protected-branches/about-protected-branches#require-status-checks-before-merging)
- [GitHub CLI の環境変数](https://cli.github.com/manual/gh_help_environment)
- [Git の GIT_ASKPASS](https://git-scm.com/docs/git)
