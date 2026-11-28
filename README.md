# Ordior

> From intent to implementation.

既存のコーディングエージェントを活用する、人間主導の軽量なソフトウェア開発オーケストレーター。

人間が設計を進め、GitHub Issueを選んで実行を開始する。Ordiorは実装・レビュー・必要な修正・CI確認をつなぎ、最終マージは人間が判断する。エージェントの標準機能、git、gh、Skillsを優先する。

## 開発状況

初期設計・技術検証段階。現時点ではアプリケーション本体は未実装。

想定構成: Go / SQLite / REST・SSE / Svelte 5・SvelteKit (SPA) / TypeScript / 標準CSS。Linux ARM64・AMD64を対象とし、PC・スマートフォンのブラウザから利用する。

## 開発の始め方

- [初期仕様](docs/bootstrap.md) と [用語集](GLOSSARY.md) を確認する。
- [Phase 0のIssue案](docs/phase-0.md) から、合意済みの検証Issueを登録する。
- [開発ルール](AGENTS.md) と [Factory Skills](docs/factory-skills.md) に従ってIssue単位で開発する。

Codex用Skillsは `.agents/skills/` に配置済み。Claude Codeにも同じ内容を使う場合、Linux/WSLのリポジトリルートで、既存設定がないことを確認して次を実行する。

```bash
mkdir -p .claude
ln -s ../.agents/skills .claude/skills
```

リンクの認識は各ハーネスで確認する。利用できない環境では個人側のSkills設定で同じディレクトリを登録するか、手動コピーで代替する。コピーした場合は別の正本として編集しない。

公開ライセンスは未決定。Publicリポジトリであること自体は、利用・再配布の許諾を意味しない。
