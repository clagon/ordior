# factory-review

特定のコミットに対する独立したレビューを行い、修正要否を判定する。

分類：ツール連携型

`factory-commit` の観点でコミットのまとまりとsummaryも確認します。軽微な履歴の好みはマージ阻害理由にしません。

可読性とレビュー容易性も確認し、重大な保守上の問題だけをRequiredに分類します。人間向け確認点を添えます。行数だけで不合格にせず、各PRのbase/headと依存関係を確認します。

`factory-comment` の観点でコメントの正確性と必要な文脈を評価します。件数や個人の好みだけで修正を求めません。

## 使い方

Claude Codeでは `/factory-review`、Codexでは `$factory-review` と対象を指定します。

例：PR #58をレビューして / 修正後のPRを再レビューして

## 出力例

GitHubのレビュー本文と最終応答に、指摘の詳細と以下の要約を付ける。Resultは一つだけ選ぶ。

```text
Factory review
Head: <full commit SHA>
Result: pass | changes_required | needs_input | blocked
Required: <IDs or none>
Optional: <IDs or none>
Needs input: <IDs or none>
```

`needs_input` は `changes_required` に優先する。`pass` は未解決の必須指摘・判断待ちがなく必要なレビューが成立した場合。PR URL・投稿先・検証結果も返す。

## 依存・セットアップ

共通Agent Skills形式です。利用中のハーネスのSkillsディレクトリにこのフォルダを配置してください。対象リポジトリの開発環境とgitを利用します。GitHub操作には認証済みghが必要です（設計のローカル調査では任意）。`git --version`、`gh --version`、リポジトリ内で `gh repo view` が正常終了するか確認してください。読み取り成功は書き込み権限の保証ではありません。

## よくあるエラー

head変更時は古いレビューを合格扱いせず、投稿不可・検証不可の場合はblockedとして報告します。 依存の導入・ログインは利用者が必要に応じて実施します。Skillは権限の強制機構ではありません。

## 共通Skillとの連携

`factory-test`・`factory-refactor`・`factory-docs` の観点を必要に応じて参照します。評価のみで、対象コードや文書の編集は行いません。

## 参考・ライセンス

- [xs-skill-creator](https://github.com/karaage0703/ai-assistant-workspace/blob/main/skills/xs-skill-creator/SKILL.md)：構成・品質指針を参考にしたものです。
- [Agent Skills specification](https://agentskills.io/specification)
- [Matt Pocock Skills](https://github.com/mattpocock/skills)：開発手法の参考。

本文は今回の要件から独自に作成しており、参考元の本文を再配布していません。xs-skill-creatorの参考元は[MIT License](https://github.com/karaage0703/ai-assistant-workspace/blob/main/LICENSE)（Copyright (c) 2026 karaage）です。他の参考元のライセンスは各リポジトリを参照してください。本成果物の公開ライセンスは未指定です。
