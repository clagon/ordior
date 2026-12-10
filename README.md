# Ordior

> From intent to implementation.

既存のコーディングエージェントを活用する、人間主導の軽量なソフトウェア開発オーケストレーター。

人間が設計を進め、GitHub Issueを選んで実行を開始する。Ordiorは実装・レビュー・必要な修正・CI確認をつなぎ、最終マージは人間が判断する。エージェントの標準機能、git、gh、Skillsを優先する。

## 開発状況

Phase 1のアプリケーション基本構成を実装中。Issue #24ではloopback限定のGo HTTPサーバーと静的SvelteKit SPAの埋め込みまでを対象とし、認証や実際のDesign / Issues / Runs機能は未実装。

想定構成: Go / SQLite / REST・SSE / Svelte 5・SvelteKit (SPA) / TypeScript / 標準CSS。Linux ARM64・AMD64を対象とし、PC・スマートフォンのブラウザから利用する。

## 開発の始め方

- [用語集](GLOSSARY.md) を確認する。初期仕様とPhase 0の検証計画は別途整備予定。
- [開発ルール](AGENTS.md) と [Factory Skills](docs/factory-skills.md) に従ってIssue単位で開発する。
- Issue #7 の検証専用WSL2での人間による実測結果は [`spikes/os-isolation/WSL2-RESULTS.md`](spikes/os-isolation/WSL2-RESULTS.md) を参照する。採用候補と準備条件は [`COMPOSITION.md`](spikes/os-isolation/COMPOSITION.md) に記録している。

## アプリ基盤の開発

- Goは標準ライブラリだけを使い、moduleの最低versionを1.26.0とする。確認環境のGo 1.26.2でbuild/testする。
- Node.js 24 LTSとnpm 11.19.1を使う。Node 24はVite 8のNode.js要件を満たし、npm versionは `packageManager` で固定する。
- SvelteKit 3.5.0、adapter-static 4.0.1、Svelte 5.60.2、Vite 8.4.1、TypeScript 6.0.3、svelte-check 4.7.9、ESLint 10.16.0、eslint-plugin-svelte 3.24.1、TypeScript parser 8.74.0を使用する。全依存は `web/package-lock.json` で固定する。
- clean checkoutでは `cd web && npm ci` の後、リポジトリrootで `make test`、`make vet`、`make build` を実行する。`make test` はfrontendのtypecheck・lint・build artifact testとGo testを実行する。
- `make build` は `internal/site/dist/` の静的成果物をgo:embedで単一binaryへ埋め込む。実行は `./ordior -listen 127.0.0.1:8080`。listen指定はliteral loopback IPだけを受け付け、hostname、wildcard、LANアドレスを拒否する。
- `make cross-build` はLinux AMD64・ARM64向けbinaryをcross-buildする。cross-buildは各architecture上のnative実行確認を意味しない。
- 初期画面は基盤確認用であり、Design / Issues / Runs、認証、保存、Harness、GitHub連携はまだ動作しない。

Codex用Skillsの正本は [`.agents/skills/`](.agents/skills/) に配置する。Claude Code用の `.claude/skills` は同じディレクトリへのシンボリックリンクとする。Linux/WSLではclone後にリンクとSkillの認識を確認する。リンクを利用できない環境では、個人側のSkills設定または手動コピーで代替し、正本を重複管理しない。

公開ライセンスは未決定。Publicリポジトリであること自体は、利用・再配布の許諾を意味しない。
