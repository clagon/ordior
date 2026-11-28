# factory-fix-review

レビュー指摘の妥当性を確認し、必要な修正とその根拠を既存PRに残す。

分類：自動実行型（git・gh連携）

コミットには `factory-commit` を参照し、日本語summaryの追加コミットを基本とします。

必要な修正を追跡しやすいコミットにし、必要に応じて既存PR本文の確認点も更新します。Stacked PRの下位変更では上位の影響を確認し、公開済み履歴の書き換えは人間に委ねます。

変更した契約や制約のコメントは `factory-comment` の観点で更新します。

## 使い方

Claude Codeでは `/factory-fix-review`、Codexでは `$factory-fix-review` と対象を指定します。

例：PR #58の最新レビュー指摘に対応して

## 出力例

- PR URL / レビュー対象head / 現在head
- R1：修正済み / 反論 / 解決済み / 判断待ち（根拠）
- 検証結果（未実施も含む）
- 次の工程：再レビュー / 回答待ち / 停止（理由）

## 依存・セットアップ

共通Agent Skills形式です。利用中のハーネスのSkillsディレクトリにこのフォルダを配置してください。対象リポジトリの開発環境とgitを利用します。GitHub操作には認証済みghが必要です（設計のローカル調査では任意）。`git --version`、`gh --version`、リポジトリ内で `gh repo view` が正常終了するか確認してください。読み取り成功は書き込み権限の保証ではありません。

## よくあるエラー

指摘が曖昧、認証不可、外部変更ありの場合は作業を保全して停止します。 依存の導入・ログインは利用者が必要に応じて実施します。Skillは権限の強制機構ではありません。

## 共通Skillとの連携

`factory-test`・`factory-refactor`・`factory-docs` を必要に応じて参照します。追加の必須工程にはしません。

## 参考・ライセンス

- [xs-skill-creator](https://github.com/karaage0703/ai-assistant-workspace/blob/main/skills/xs-skill-creator/SKILL.md)：構成・品質指針を参考にしたものです。
- [Agent Skills specification](https://agentskills.io/specification)
- [Matt Pocock Skills](https://github.com/mattpocock/skills)：開発手法の参考。

本文は今回の要件から独自に作成しており、参考元の本文を再配布していません。xs-skill-creatorの参考元は[MIT License](https://github.com/karaage0703/ai-assistant-workspace/blob/main/LICENSE)（Copyright (c) 2026 karaage）です。他の参考元のライセンスは各リポジトリを参照してください。本成果物の公開ライセンスは未指定です。
