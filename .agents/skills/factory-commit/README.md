# factory-commit

分類：ツール連携型（git）

Issueの目的とPRのレビュー単位の中で、コミットを一つの関心・変更理由ごとに構成します。日本語summaryを使用し、関連する実装とテストをまとめます。コミット数や行数の固定制限はありません。

## 使い方

Claude Code: `/factory-commit 今回の変更を関心ごとにコミットして`  
Codex: `$factory-commit 今回の変更を関心ごとにコミットして`

`factory-implement` と `factory-fix-review` からも参照されます。追加の必須工程や別のエージェント起動は不要です。分割案だけの依頼にも対応します。

## 出力例

```text
refactor(project): リポジトリの検証処理を共通化する
feat(project): プロジェクト登録と重複チェックを追加する
```

作成した各コミットのSHA、分割理由、検証結果、残差分も報告します。summaryの日本語化はこのパッケージの方針であり、既存プロジェクトの言語規約と衝突する場合は確認します。本文も日本語を基本とします。

## 依存・セットアップ

ハーネスのSkillsディレクトリへ配置し、対象リポジトリのルートで使用します。gitと対象の開発環境が必要です。`git --version` と `git status --short` の正常終了で利用可能かを確認できます。GitHub CLIや認証は不要です。gitがなければ分割案・メッセージ案のみ提示します。導入や設定変更は利用者に委ねます。

## よくあるエラー

ステージ済みの別作業が混在している場合は対象を確認し、他者の作業を保全します。署名やフックの失敗、検証不可の場合は理由を明示します。公開済み履歴は追加コミットで修正し、書き換えが必要なら人間が判断します。Pushやマージを実施するSkillではありません。

## 参考・ライセンス

- [Conventional Commits](https://www.conventionalcommits.org/ja/v1.0.0/)：メッセージ形式の参考（仕様はCC BY 3.0）。
- [xs-skill-creator](https://github.com/karaage0703/ai-assistant-workspace/blob/main/skills/xs-skill-creator/SKILL.md)：構成・品質指針の参考（[MIT](https://github.com/karaage0703/ai-assistant-workspace/blob/main/LICENSE)）。
- [Agent Skills specification](https://agentskills.io/specification)：共通形式の参考。

本文は今回の要件から新規作成。公開ライセンスは未指定です。
