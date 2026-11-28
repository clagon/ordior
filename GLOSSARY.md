# Glossary

| 用語 | 定義 |
|---|---|
| Project | 一つのGitHubリポジトリに対応する管理単位。 |
| Design Session | 機能・テーマ単位の対話的な設計セッション。 |
| Run | 人間が選択した一つのIssueを処理する実行単位。 |
| Stage | Runに含まれる実装、PR作成、レビュー、修正、CI確認等の工程。 |
| Agent Session | ハーネスが管理する会話・実行セッション。設計、実装、レビューで分離する。 |
| Harness | Codex、Claude Codeなど、エージェントの実行・セッション・標準ツールを提供する環境。 |
| Skill | エージェントに開発手法や作業手順を提供する標準形式の指示。 |
| Required Finding | Issueの受け入れ条件、正しさ、安全性等に影響し、対応が必要なレビュー指摘。 |
| Optional Finding | マージを阻害しない改善提案。 |
| Review Head | レビュー判定の対象となったPRのコミットSHA。 |
| Pending Input | 人間の回答または操作承認を待つ状態・要求。 |
| Worktree | プロジェクト内の作業を分離するGit作業領域。セキュリティ境界とは別。 |
