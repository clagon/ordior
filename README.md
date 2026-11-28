# Ordior

> From intent to implementation.

既存のコーディングエージェントを活用する、人間主導の軽量なソフトウェア開発オーケストレーター。

人間が設計を進め、GitHub Issueを選んで実行を開始する。Ordiorは実装・レビュー・必要な修正・CI確認をつなぎ、最終マージは人間が判断する。エージェントの標準機能、git、gh、Skillsを優先する。

## 開発状況

初期設計・技術検証段階。現時点ではアプリケーション本体は未実装。

想定構成: Go / SQLite / REST・SSE / Svelte 5・SvelteKit (SPA) / TypeScript / 標準CSS。Linux ARM64・AMD64を対象とし、PC・スマートフォンのブラウザから利用する。

## 開発の始め方

- [初期設計](docs/bootstrap.md) と [用語集](GLOSSARY.md) を確認する。
- [Phase 0の検証計画・Issue案](docs/phase-0.md) を確認する。
- [開発ルール](AGENTS.md) と [Factory Skills](docs/factory-skills.md) に従ってIssue単位で開発する。

Codex用Skillsの正本は [`.agents/skills/`](.agents/skills/) に配置する。Claude Code用の `.claude/skills` は同じディレクトリへのシンボリックリンクとする。Linux/WSLではclone後にリンクとSkillの認識を確認する。リンクを利用できない環境では、個人側のSkills設定または手動コピーで代替し、正本を重複管理しない。

公開ライセンスは未決定。Publicリポジトリであること自体は、利用・再配布の許諾を意味しない。
