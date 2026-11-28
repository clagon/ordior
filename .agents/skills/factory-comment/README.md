# factory-comment

コードの責務・利用時の契約・判断の理由を、必要な場所で読めるようにする共通Skillです。

分類：自動実行型（実装・修正から参照する場合は判断支援としても使用）

コメントの件数や密度を増やすことは目的ではありません。実装そのものの可読性を優先し、コードだけでは分からない情報を補います。言語固有の詳細な記法はリポジトリの規約や言語の慣習に委ねます。

## 使い方

- Claude Code: `/factory-comment internal/run`
- Codex: `$factory-comment 今回の差分のコメントを見直して`

実装・修正Skillからも参照します。個別のAIセッションや追加のレビュー工程は必要ありません。レビュー担当はコメントの正確性を確認するだけで、コードを編集しません。

出力例：

- 対象：イベント取得API、実行枠管理
- 補足：再接続時の取得範囲、実行枠の所有者と解放条件
- 検証：変更前後の差分を確認、既存テスト成功（実際に確認した場合）
- 確認事項：なし

## 依存・セットアップ

利用するハーネスのSkillsディレクトリに配置します。スクリプト・追加CLI・ネットワーク接続は不要です。Gitを使う場合は `git --version` が正常終了することを確認し、利用できない場合は指定ファイルを直接調査します。対象が明確でない場合は停止します。確認のための依存導入・ログイン・設定変更は行いません。

## よくある問題

コメントが増えすぎる場合は、自明な説明を除き、重要な契約と制約に絞ります。実装と説明の矛盾や根拠のない前提を発見した場合は、関連コードを確認し、未解決なら報告します。単独のコメント編集では振る舞いを保ち、ロジックの問題は別の実装タスクに委ねます。

## 参考・ライセンス

- [Fandhe-AI/agent-cli-skills の comment-code](https://github.com/Fandhe-AI/agent-cli-skills/blob/main/skills/comment-code/SKILL.md)：責務・契約・周辺文脈を補う考え方を参考にしました。リポジトリのライセンス情報は確認できなかったため、本文・例の転載はせず新規作成しました。
- [xs-skill-creator](https://github.com/karaage0703/ai-assistant-workspace/blob/main/skills/xs-skill-creator/SKILL.md)：構成の参考（[MIT License](https://github.com/karaage0703/ai-assistant-workspace/blob/main/LICENSE)、Copyright (c) 2026 karaage）。
- [Agent Skills specification](https://agentskills.io/specification)

本成果物の公開ライセンスは未指定です。
