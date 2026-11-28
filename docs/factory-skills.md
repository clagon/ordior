# Factory Skills — v0.8

人間が開始とマージを判断し、設計・Issue化・実装・レビュー・必要な修正を既存エージェントで進めるための汎用Skillsです。今回の開発管理アプリが完成する前から使用できます。アプリ固有の仕様は含めません。

## インストール

Ordior内では `.agents/skills/` が正本であり、`.claude/skills` はそのシンボリックリンクです。clone後に各ハーネスで認識を確認してください。以下は他のリポジトリへ展開する場合の説明です。

展開後、`skills/` 内の各ディレクトリを使用するハーネスのSkillsディレクトリにコピーします。既存の同名Skillがあれば上書きせず、内容を確認してください。

- Codex: リポジトリの `.agents/skills/` またはユーザーの `~/.agents/skills/`
- Claude Code: リポジトリの `.claude/skills/` またはユーザーの `~/.claude/skills/`

Linux/WSLでのリポジトリ単位の例（展開済みディレクトリから、インストール先を実際のパスに変更）:

```bash
repo=/path/to/repository
mkdir -p "$repo/.agents/skills" "$repo/.claude/skills"
cp -rn skills/factory-* "$repo/.agents/skills/"
cp -rn skills/factory-* "$repo/.claude/skills/"
```

インストール後、必要に応じてセッションを開き直し、Skillsが認識されることを確認します。両ハーネスに対応するため、`SKILL.md` は共通形式の `name` / `description` のみを利用し、ハーネス固有の権限設定・自動起動設定は含めていません。指示本文は日本語です。Issueやレビューはリポジトリの言語規約に合わせます。

## 使用順序

| 工程 | Skill | 推奨担当 | 操作例（Claude Code） |
|---|---|---|---|
| 設計 | factory-design | 任意 | `/factory-design 機能の要件を詰めたい` |
| Issue化 | factory-issues | 設計担当 | `/factory-issues 合意済みの設計をIssueにして` |
| 実装 | factory-implement | Claude Code または Codex | `/factory-implement Issue #42` |
| レビュー | factory-review | 実装と異なるエージェント | `/factory-review PR #58` |
| 修正 | factory-fix-review | 実装担当 | `/factory-fix-review PR #58 の最新レビュー` |
| 再レビュー | factory-review | レビュー担当 | `/factory-review PR #58 を再レビュー` |
| 人間向け確認ガイド（任意） | factory-human-review | 任意のエージェント | `/factory-human-review PR #58` |

Codexでは `$factory-design` のように指定するか、Skill名を明示した自然言語で呼び出します。Skillに渡すIssue/PR番号は例です。原則として修正・再レビューは最大2サイクル（初回レビューとは別）。人間が各工程を起動するか、将来のオーケストレーターが承認済みRun内だけで遷移を管理します。新しいIssueを自動着手しません。

## 人間がレビューしやすい成果物

実装者は読みやすいコードと焦点を絞った差分、読む順番と検証結果が分かるPR本文を作ります。レビュアーは可読性・保守性も確認し、具体的な支障がある場合のみRequiredとします。修正者は指摘と差分の対応を追いやすくし、必要に応じてPR本文を更新します。

任意の `factory-human-review` は最新headを基準に人間向けの確認ガイドを返します。既存のAIレビューを再実行するためのSkillではなく、追加の自動実行工程にもなりません。マージ可否は人間が判断します。

v0.7から更新する場合は変更された既存Skillを確認して置き換え、factory-test・factory-refactor・factory-docsを追加してください（上記の新規導入コマンドは既存ファイルを上書きしません）。

## テスト・構造改善・ドキュメント

| 共通Skill | 方針 | 主な参照元 |
|---|---|---|
| factory-test | 契約・リスクに対応する読みやすいテスト。TDDは任意 | 実装・修正・レビュー |
| factory-refactor | 具体的な支障を解消し、振る舞いを保持 | 実装・修正・レビュー |
| factory-docs | 正本の整合性と必要な知識の維持 | 設計・実装・修正・レビュー |

単独でも利用できる共通Skillであり、追加のエージェント起動や必須工程は不要です。レビューは観点の参照のみ。テスト・構造改善・文書同期は親工程の承認済み範囲内で行い、開発ルールや仕様の新たな合意は人間に委ねます。

ADRは原則として作成せず、長期的な影響・重要な代替案やトレードオフ・既存成果物では復元困難な判断理由の3条件を満たす場合だけ提案し、人間の合意を得て記録します。

## コードコメント

`factory-comment` は実装・修正中に参照する共通Skillです。単独でコメントを追加・見直すこともできます。責務、利用時の契約、設計意図、非自明な制約を必要な箇所に残し、コメントの密度は固定しません。言語固有の形式は既存規約に委ねます。規約がなければ簡潔な日本語を基本とします。独立した必須工程は増やしません。コメントのみの依頼では振る舞いを変更せず、レビューでは評価のみ行います。

## コミットの分割とメッセージ

`factory-commit` は実装・修正Skillから参照する共通Skillです。単独でも利用でき、別の必須工程にはなりません。1 Issue = 1目的、1 PR = 1レビュー単位、1 Commit = 1関心を基本にします。コミットは関連するテストを含め、依存順に読み進められる構成を目指します。行数・ファイル数の固定上限はありません。

コミットメッセージのsummaryは日本語、既存規約がなければ英語type・任意の英語scopeのConventional Commits形式とします（例：`fix(auth): 期限切れトークンの再利用を防ぐ`）。本文も日本語を基本にします。既存の言語規約との衝突は確認します。公開後は追加コミットを基本とし、履歴の書き換えは人間の判断に委ねます。マージ方式はプロジェクトの設定に従います。

## Issue・PRの分割

1 Issue = 1つの検証可能な成果、1 Issue = 1 PRを基本にします。手書き差分の追加＋削除（テスト・CSS・設定・SQLを含む）は200〜400行を目安、500〜600行で分割を検討、600行超は分割案か理由を提示。ドキュメント・生成物・lockfile・純粋な移動は別評価します。数値は上限の強制ではなく、レビュー負荷を減らす判断基準です。独立成果に分割できない場合は順次PR、依存があり先行マージを待てない場合はStacked PRを検討します。

Stacked PRはオプションで、GitHub公式の [gh-stack Skill](https://github.com/github/gh-stack/blob/main/skills/gh-stack/SKILL.md) に操作を委ねます。必要な場合だけ利用者が `gh extension install github/gh-stack`、`gh skill install github/gh-stack` を実行します。未導入・未対応なら通常PRで進めるか分割案を再検討します。マージは人間のみ、公開済み履歴の書き換えは自動実行せず、影響するレビューを再確認します。公式Skillは同梱していません。

## PRの最終確認

最新headに対するレビュー合格・必須チェック・競合の有無を確認し、人間がDraft解除とマージを行います。Draftの状態では実行されないCIがある場合は、Draft解除後に改めてチェックを確認します。レビュー省略を明示的に選んだ場合でも、GitHubの必須ルールは迂回しません。未解決の必須指摘や仕様の疑問があれば停止します。

## 運用と権限

- `git` / `gh` を直接利用。専用MCP・外部フレームワーク・親AIによる自動委譲は不要。
- 公式CLIで認証済みの環境を利用。認証情報をSkill内に記載・抽出・収集しません。`gh auth status` 等で接続を確認できます。GitHub Appを使う場合、秘密鍵はエージェントに渡さず、環境側が対象リポジトリ限定の短命トークンを供給します。
- Skillsは行動指針であり、セキュリティ境界ではありません。ハーネス固有の許可・承認・禁止、OS隔離、GitHub側のブランチ保護を別途設定してください。GitHub Appの権限、プラン、Rulesetsによって人間のみのマージを強制できるかが異なります。
- GitHubのIssue・PR・レビューを成果物の正本とし、用語集・ADR以外の永続仕様書を強制しません。
- `factory-issues` は合意済みの内容のみ公開し、`factory-implement` は明示的に指定されたIssueのみ実行します。
- 初期の固定ワークフローは人間が管理します。将来はレビュー結果・head SHA・PR状態などをアプリで検証し、状態遷移を制御できます。Skillsだけで回数制限やマージ禁止を強制できるわけではありません。

## 初回の使い方（今回のアプリ）

1. 開発リポジトリを準備し、既存の開発ルールを確認する。
2. 合意済みのプロダクト設計を設計担当に渡し、`factory-issues` でPhase 0の技術検証などからIssue化する。今回の設計はこのパッケージに含まれていないため、別途渡す必要があります。
3. 実装担当に最初のIssueを指定し、Draft PRを作る。別のエージェントでレビューする。
4. 必須の指摘だけを修正し、再レビューする。合格後、人間がマージする。
5. 次のIssueを手動で選択する。

## 検証状況

命名規則のみユーザー指定により xs- 接頭辞を省略しています。既に v0.2 を導入している場合は、旧 xs-factory-* を確認のうえ取り除いてから新しい名前で登録してください。

xs-skill-creatorのチェックリストと共通Agent Skills形式の静的検査を実施。Codex / Claude Code実機での起動、gh認証、GitHub操作、レビュー精度は未検証です。まずテスト用のリポジトリで試し、必要な箇所だけ改善してください。

参考: [Agent Skills specification](https://agentskills.io/specification), [Claude Code skills](https://code.claude.com/docs/en/skills), [Matt Pocock skills](https://github.com/mattpocock/skills)。本文は今回の要件から新規作成しており、既存Skillsのコピーではありません。

構成の参考: [xs-skill-creator](https://github.com/karaage0703/ai-assistant-workspace/blob/main/skills/xs-skill-creator/SKILL.md)。各SkillのREADMEに依存・使用例・エラー時の挙動を記載しています。公開ライセンスは未指定です。
