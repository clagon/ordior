# factory-issues

設計の内容を、元のチャットなしで実装できるGitHub Issueへ変換する。

分類：ツール連携型

人間が独立して理解・検証できる変更単位に分けます。Vertical Sliceを優先し、200〜400行を目安、500〜600行を分割検討の目安とします。600行超は分割案か理由を提示します。詳細は `references/slicing.md`。

## 使い方

Claude Codeでは `/factory-issues`、Codexでは `$factory-issues` と対象を指定します。

例：合意済みの設計をIssueにして

## 出力例

Issue案の例：
- 背景：端末移行時に設定を引き継ぎたい
- 仕様：JSONに出力し、認証情報は除外する
- 受け入れ条件：復元可能な形式で出力し、回帰テストが通る
- 依存：なし
- 想定差分：200〜350行（概算）
- PR計画：1件

登録後：Issue URL、着手可否、未登録項目（あれば）。

## 依存・セットアップ

共通Agent Skills形式です。利用中のハーネスのSkillsディレクトリにこのフォルダを配置してください。対象リポジトリの開発環境とgitを利用します。GitHub操作には認証済みghが必要です（設計のローカル調査では任意）。`git --version`、`gh --version`、リポジトリ内で `gh repo view` が正常終了するか確認してください。読み取り成功は書き込み権限の保証ではありません。

## よくあるエラー

認証・権限不足時は案を返します。接続確認を繰り返さず、再開前に重複を確認します。 依存の導入・ログインは利用者が必要に応じて実施します。Skillは権限の強制機構ではありません。

## 参考・ライセンス

- [xs-skill-creator](https://github.com/karaage0703/ai-assistant-workspace/blob/main/skills/xs-skill-creator/SKILL.md)：構成・品質指針を参考にしたものです。
- [Agent Skills specification](https://agentskills.io/specification)
- [Matt Pocock Skills](https://github.com/mattpocock/skills)：開発手法の参考。

本文は今回の要件から独自に作成しており、参考元の本文を再配布していません。xs-skill-creatorの参考元は[MIT License](https://github.com/karaage0703/ai-assistant-workspace/blob/main/LICENSE)（Copyright (c) 2026 karaage）です。他の参考元のライセンスは各リポジトリを参照してください。本成果物の公開ライセンスは未指定です。
