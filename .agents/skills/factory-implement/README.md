# factory-implement

選択されたIssueを、既存の開発ルールと標準CLIを使ってDraft PRまで進める。

分類：自動実行型（git・gh連携）

コミットの整理は `factory-commit` を参照します。1関心ごとに日本語summaryで履歴を構成します。

読みやすいコード・差分と、読む順番・検証結果・残るリスクを含むPR本文を作ります。`references/` に具体例があります。

コメントの設計は `factory-comment` を参照し、実装中に必要な文脈を補います。

## 使い方

Claude Codeでは `/factory-implement`、Codexでは `$factory-implement` と対象を指定します。

例：Issue #42を実装して

## 出力例

- Issue：#42
- Draft PR：URL
- Head：完全なコミットSHA
- 変更概要
- 検証：実行コマンド・結果・未実施理由
- 状態：レビュー待ち / 回答待ち / 停止（理由）

## 依存・セットアップ

共通Agent Skills形式です。利用中のハーネスのSkillsディレクトリにこのフォルダを配置してください。対象リポジトリの開発環境とgitを利用します。GitHub操作には認証済みghが必要です（設計のローカル調査では任意）。`git --version`、`gh --version`、リポジトリ内で `gh repo view` が正常終了するか確認してください。読み取り成功は書き込み権限の保証ではありません。

Stacked PRは任意です。利用者が必要に応じて `gh extension install github/gh-stack` と `gh skill install github/gh-stack` を実行し、公式Skillが認識されることを確認します。`gh stack --help` が成功し、対象リポジトリで利用可能な場合に限り使用します。利用できなければ順次PRへ戻すか安全に停止します。公式Skillは同梱しません。詳細は `references/stacked-pr.md`。

## よくあるエラー

認証やCLIが利用できない場合は、ローカル作業を保持して公開を停止します。既存PRを確認してから再開します。 依存の導入・ログインは利用者が必要に応じて実施します。Skillは権限の強制機構ではありません。

## 共通Skillとの連携

`factory-test`・`factory-refactor`・`factory-docs` を必要に応じて参照します。追加の必須工程にはしません。

## 参考・ライセンス

- [xs-skill-creator](https://github.com/karaage0703/ai-assistant-workspace/blob/main/skills/xs-skill-creator/SKILL.md)：構成・品質指針を参考にしたものです。
- [GitHub公式 gh-stack Skill](https://github.com/github/gh-stack/blob/main/skills/gh-stack/SKILL.md)（操作の参照先、同梱なし）
- [Agent Skills specification](https://agentskills.io/specification)
- [Matt Pocock Skills](https://github.com/mattpocock/skills)：開発手法の参考。

本文は今回の要件から独自に作成しており、参考元の本文を再配布していません。xs-skill-creatorの参考元は[MIT License](https://github.com/karaage0703/ai-assistant-workspace/blob/main/LICENSE)（Copyright (c) 2026 karaage）です。他の参考元のライセンスは各リポジトリを参照してください。本成果物の公開ライセンスは未指定です。
