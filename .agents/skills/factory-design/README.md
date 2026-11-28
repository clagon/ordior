# factory-design

コードを根拠に、一問ずつ重要な判断を合意し、Issue化に必要な設計をまとめる。

分類：対話型

重要な状態遷移や責務の境界を対話で明確にし、段階的に安全に実装できる成果単位も検討します。

## 使い方

Claude Codeでは `/factory-design`、Codexでは `$factory-design` と対象を指定します。

例：仕様を詰めたい：実行履歴画面を追加したい

## 出力例

- 目的・期待する振る舞い
- 重要な制約・判断と理由
- 受け入れ条件・対象外・依存関係
- 未決事項
- 必要な場合のみ、用語集・ADRの差分案
- 次の工程：Issue化（承認待ち）

## 依存・セットアップ

共通Agent Skills形式です。利用中のハーネスのSkillsディレクトリにこのフォルダを配置してください。対象リポジトリの開発環境とgitを利用します。GitHub操作には認証済みghが必要です（設計のローカル調査では任意）。`git --version`、`gh --version`、リポジトリ内で `gh repo view` が正常終了するか確認してください。読み取り成功は書き込み権限の保証ではありません。

## よくあるエラー

GitHubを参照できない場合は提供済みの資料とコードを使い、未確認の仕様を区別します。 依存の導入・ログインは利用者が必要に応じて実施します。Skillは権限の強制機構ではありません。

## 共通Skillとの連携

`factory-docs` を参照して知識の残し先を検討します。文書への反映は合意後に行います。

## 参考・ライセンス

- [xs-skill-creator](https://github.com/karaage0703/ai-assistant-workspace/blob/main/skills/xs-skill-creator/SKILL.md)：構成・品質指針を参考にしたものです。
- [Agent Skills specification](https://agentskills.io/specification)
- [Matt Pocock Skills](https://github.com/mattpocock/skills)：開発手法の参考。

本文は今回の要件から独自に作成しており、参考元の本文を再配布していません。xs-skill-creatorの参考元は[MIT License](https://github.com/karaage0703/ai-assistant-workspace/blob/main/LICENSE)（Copyright (c) 2026 karaage）です。他の参考元のライセンスは各リポジトリを参照してください。本成果物の公開ライセンスは未指定です。
