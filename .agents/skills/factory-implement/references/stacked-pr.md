# Stacked PR（任意）

1 Issue = 1 PRが基本。独立した成果ならIssueを分割する。同一目的を複数PRにする場合も、順次マージできるなら通常PRを優先する。

## 利用条件

利用者がStacked PRを承認した場合のみ、インストール済みの公式 `gh-stack` Skillを参照する。`git --version`（公式Skillの要求バージョンを満たすこと）、`gh --version`、`gh stack --help`、対象リポジトリで `gh repo view` の正常終了を確認する。CLIの存在だけでは対象リポジトリのStacked PR対応・書き込み権限は保証されない。利用可能な公式Skillと対象リポジトリでの対応を確認できなければ、通常の順次PRへ戻すか、同一目的を保てる安全な分割案を人間に提示して停止する。確認だけで導入、ログイン、設定変更を実施しない。同じ失敗を繰り返さない。

## 運用上の境界

- 各層の目的、依存、base/head、テスト、マージ順を実装前に合意する。各PRをDraftにし、依存先との差分を人間が読める状態にする。
- 操作手順・フラグは公式Skillおよび導入済みCLIのhelpに従う。自動生成されたPR本文は各層のレビュー用に整え、最終PR以外は `Refs #42` のような参照にする。
- Factoryの人間主導ルールを優先する。マージ・自動マージ・保護ルールの迂回は人間に委ねる。公開済み履歴の書き換えが必要な場合は停止し、対象ブランチ・他者変更・影響を人間に提示する。`sync` や `push` などの間接的な履歴書き換えも事前に確認する。自動で強制Pushしない。
- 中断・失敗時は既存PRと各層の状態を照合する。重複作成せず、実行できなかった層を明示する。下位変更で影響する上位のレビューは再確認し、各PRの最新base/headとCIを人間に渡す。

参照：[GitHub公式 gh-stack Skill](https://github.com/github/gh-stack/blob/main/skills/gh-stack/SKILL.md)、[Stacked PR quickstart](https://docs.github.com/en/pull-requests/get-started/stacked-prs-quickstart)。公式Skillは同梱しない。
