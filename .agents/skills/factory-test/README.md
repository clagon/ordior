# factory-test

受け入れ条件とリスクに対応するテストを、既存の実行環境で設計・実装します。

分類：自動実行型（設計・レビューから参照する場合は判断支援としても使用）

## 使い方

- Claude Code: `/factory-test 今回の不具合の回帰テストを追加して`
- Codex: `$factory-test 今回の不具合の回帰テストを追加して`

親工程から参照する場合はその作業範囲を引き継ぎます。追加セッションや必須工程は不要です。レビュー担当は評価のみ行い、対象コード・文書を編集しません。

出力：対象・変更または変更不要の理由・実行した検証・未検証事項。詳細は [SKILL.md](SKILL.md) と [具体例](references/examples.md) を参照してください。

## 依存・セットアップ

使用するハーネスのSkillsディレクトリへ配置します。専用スクリプトや追加CLIは不要です。Gitを使用する場合は `git --version` を確認し、利用できない場合は指定ファイルと既存設定を直接調査します。テスト等はプロジェクトの既存環境を使います。確認のみのための導入・ログイン・設定変更は行いません。

## よくある問題

テストランナーや依存が利用できない場合は、テスト案・未検証範囲を報告します。テストの失敗を隠すために期待値を変更しません。

## 参考・ライセンス

- [xs-skill-creator](https://github.com/karaage0703/ai-assistant-workspace/blob/main/skills/xs-skill-creator/SKILL.md)：構成の参考（[MIT License](https://github.com/karaage0703/ai-assistant-workspace/blob/main/LICENSE)、Copyright (c) 2026 karaage）。
- [Agent Skills specification](https://agentskills.io/specification)

今回の要件に基づく新規作成です。本成果物の公開ライセンスは未指定です。
