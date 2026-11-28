# Ordior development guide

## 開発方針

- Human-driven / On-demand: 指定されたIssueを対象とし、人間の判断で着手・最終マージする。
- Native-first / Skills-first: git・gh、ハーネスの標準ツール・Skills・権限制御を優先する。アプリ独自の抽象化は固有機能に限定する。
- GitHub-native: Issue・PR・レビューを成果物の正本とする。現行動作はコードとテストで確認し、将来の意図はIssueで明示する。
- Recoverable / Verify outcomes: 中断から再開可能にし、完了報告だけでなくGitHubや作業領域の実状態を確認する。
- Least privilege: 認証情報と作業領域を分離する。権限の強制はSkillではなくハーネス・OS・GitHub側の制御に委ねる。

## 技術スタック

Go、SQLite、REST + SSE、Svelte 5 Runes、SvelteKit SPA (adapter-static)、TypeScript、Scoped CSS と CSS Custom Properties、必要に応じてBits UI、Lucide。Tailwind CSSやUtility-first CSSは採用しない。静的成果物をGoに組み込む構成を目指す。Linux ARM64・AMD64、systemd、Tailscale経由のアクセスを想定する。

## 開発フロー

1. 設計は `factory-design`、Issue化は `factory-issues` を使う。
2. 人間が指定したIssueを `factory-implement` で実装し、Draft PRを作成する。
3. 別セッションで `factory-review` を実施し、必要な指摘のみ `factory-fix-review` で対応する。修正・再レビューは原則2サイクルまで。
4. 最新headのレビュー結果・必須チェック・競合状態を確認する。人間がDraft解除・マージを判断する。

共通Skillは必要に応じて参照し、追加の必須工程にしない。人間向け確認には任意の `factory-human-review` を使用できる。Skill一覧と使い方は [Factory Skills](docs/factory-skills.md) を参照する。

1 Issueは1目的、1 PRはレビュー可能な単位、1 Commitは1関心を基本とする。手書き差分は200〜400行を目安とし、500〜600行で分割を検討する。コミットsummaryは日本語とする。詳細は各Skillに委ねる。

作業範囲を変える必要がある場合は質問する。mainへの直接Push、強制Push、エージェントによるマージは避ける（人間の最終判断と履歴を保護するため）。認証情報・実際の環境の識別子・機密ログは公開成果物に含めない。

## ドキュメント

`GLOSSARY.md` は共有用語、ADRは原則として作成しない。長期的な影響、重要な代替案・トレードオフ、既存成果物から理由を復元できないことの3条件が揃い、人間が合意した場合のみ `docs/adr/` に簡潔に残す。`docs/bootstrap.md` は初期設計の入力であり、コードと二重管理する恒久仕様書ではない。Issueと既存コードの矛盾が重大な場合は人間に確認する。追加の設計書は必要性がある場合のみ作る。

## 検証

Issueの受け入れ条件に対応するテストと、影響範囲の既存テストを実行する。未実施の検証は理由を添える。技術検証段階では、環境・バージョン・再現手順・観測結果・未解決事項をPRに残す。実機未確認の機能を利用可能と断定しない。
