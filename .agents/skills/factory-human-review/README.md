# factory-human-review

AIレビュー後などに、PRの重要な箇所と人間が判断すべき点を案内する任意の読み取り専用Skillです。独立レビューを置き換えず、追加の必須工程にもなりません。

複数PRでは依存順に案内し、各PRの重点確認点を区別します。

分類：ツール連携型（思考支援）

## 使い方

Claude Code: `/factory-human-review PR #58`、Codex: `$factory-human-review PR #58`。

## 出力例

- 変更の要点：レビュー後のpushで古い判定を無効化する（例）
- 読む順番：工程遷移 → 判定関数 → 回帰テスト
- 確認点：並行push時の仕様・未検証事項
- 状態：AIレビュー対象head、CI、競合、残るリスク

## 依存・セットアップ

利用中のハーネスのSkillsディレクトリに配置します。GitHub上の情報の確認には認証済みghが必要です。`gh --version` と対象リポジトリで `gh pr view 58`（番号は対象に置き換える）の正常終了を確認してください。ローカル差分や提供された情報だけでも部分的な案内が可能です。

## よくあるエラー

認証不足やCLIがない場合は、取得できた情報だけを案内し、GitHub上の判定は未確認とします。head変更時は古いガイドを無効として再確認します。CIが保留の場合は合格とは扱いません。PRへの投稿・承認・マージは行いません。

## 参考・ライセンス

- [xs-skill-creator](https://github.com/karaage0703/ai-assistant-workspace/blob/main/skills/xs-skill-creator/SKILL.md)：構成・品質指針を参考にしたものです。
- [Agent Skills specification](https://agentskills.io/specification)
- [Matt Pocock Skills](https://github.com/mattpocock/skills)：開発手法の参考。

本文は今回の要件から独自に作成しており、参考元の本文を再配布していません。xs-skill-creatorの参考元は[MIT License](https://github.com/karaage0703/ai-assistant-workspace/blob/main/LICENSE)（Copyright (c) 2026 karaage）です。他の参考元のライセンスは各リポジトリを参照してください。本成果物の公開ライセンスは未指定です。
