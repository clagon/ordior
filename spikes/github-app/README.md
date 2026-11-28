# GitHub App 認証の技術検証

GitHub App の秘密鍵で短命な App JWT を生成し、対象リポジトリと必要最小限の権限に絞った installation token を発行する Go spike。秘密鍵、App ID、Installation ID、リポジトリ名は実行時に渡す。秘密鍵と token の値は出力しない。

## 前提

- Go、Git、GitHub CLI (`gh`) が利用できること
- `ordior-dev` が検証用リポジトリだけにインストールされていること
- App に `Contents`、`Issues`、`Pull requests` の read/write 権限が付与されていること。各実行では、必要なモードに合わせて read/write のどちらかを token に要求する
- 検証用リポジトリに既定ブランチと初期コミットがあること
- scope 検証用に、存在する private repository を一つ用意すること。その repository には `ordior-dev` をインストールしない
- Go プロセスから `api.github.com`、`github.com` と GitHub CLI が使う API へ HTTPS 接続できること

秘密鍵はエージェントやこのリポジトリへコピーせず、作業者の保護されたローカルパスに置く。ファイル権限を所有者のみ読める状態にする。App ID、Installation ID、リポジトリ名は秘密ではないが、実環境の識別子なので PR やログには記載しない。

## 認証不要のテスト

このディレクトリで実行する。ネットワーク、秘密鍵、GitHub App は使わない。

```sh
GO111MODULE=off go test -race ./...
GO111MODULE=off go vet ./...
```

## 書き込み可能 token の実地検証

次のコマンドは clone/fetch を行い、検証ブランチを push し、Issue と Draft PR を作成する。すべての変更は指定した検証用リポジトリ内だけに作られる。実行後は Draft PR と Issue を確認し、手動で閉じてから検証ブランチを削除する。

```sh
cd spikes/github-app
go version
git --version
gh --version
uname -sm

GO111MODULE=off go run . \
  -app-id 123456 \
  -installation-id 78901234 \
  -repository YOUR_ACCOUNT/ordior-dev-test \
  -private-key /secure/path/ordior-dev.private-key.pem \
  -mode write
```

App ID、Installation ID、repository 名、秘密鍵パスは例の値を実際の値に置き換える。private key や installation token をコマンド引数や環境変数として渡さない。プログラムが秘密鍵を読み、token を発行し、同一プロセス内で Git と `gh` に一時的に渡す。

成功時は token の期限、権限、対象 repository、Git 操作の結果、Issue URL、Draft PR URL が表示される。token 自体は表示されない。

## 読み取り専用権限の拒否確認

同じ App と検証用 repository を使う。token 発行要求の権限を read に絞り、clone/fetch が成功し、push と Issue 作成が GitHub から拒否されることを確認する。

```sh
GO111MODULE=off go run . \
  -app-id 123456 \
  -installation-id 78901234 \
  -repository YOUR_ACCOUNT/ordior-dev-test \
  -private-key /secure/path/ordior-dev.private-key.pem \
  -mode readonly
```

拒否は GitHub の 403/404 または `Resource not accessible by integration` 等で確認する。通信障害など、権限拒否と識別できない失敗は成功扱いしない。読み取り専用 token が誤って push/Issue 作成できた場合はコマンドを失敗にし、作成されたブランチ名や Issue URL を出力する。

## 対象外 repository の拒否確認

存在する private repository を指定する。その repository を `ordior-dev` のインストール対象に含めないでおく。公開 repository だと匿名読み取りが成功して検証にならない。

```sh
GO111MODULE=off go run . \
  -app-id 123456 \
  -installation-id 78901234 \
  -repository YOUR_ACCOUNT/ordior-dev-test \
  -private-key /secure/path/ordior-dev.private-key.pem \
  -mode scope \
  -outside-repository YOUR_ACCOUNT/private-not-installed
```

発行された token で対象外 repository を読み取れず、GitHub API が 403 または 404 を返すことを確認する。GitHub はアクセス権のない private repository を 404 として返す場合がある。

## token の期限・再実行・中断

- App JWT の有効期間は9分で、GitHub の上限10分以内。`iat` は時計ずれを考慮して現在時刻より60秒前に設定する。
- installation token は応答の `expires_at` を記録し、GitHub の期限（通常1時間）を表示する。token はキャッシュ・更新せず、各実行で新しく発行する。
- 検証中に token が期限切れになった場合は GitHub の認証エラーで終了する。コマンドを再実行すると新しい JWT/token を発行する。期限切れ後の操作を自動再試行しない。
- Ctrl-C/SIGTERM は現在の HTTP/Git/gh 子プロセスを停止し、通常は一時作業ディレクトリを削除する。SIGKILL やホスト停止では削除処理が実行されない場合があるが、一時ディレクトリに token や秘密鍵は保存しない。残った検証ファイルは手動で削除する。
- token は親 Go プロセスのメモリと Git/gh 子プロセスの一時環境にだけ渡す。Git の既存 credential helper を無効にし、Git credential helper は検証対象の HTTPS repository にだけ token を返す。GitHub CLI は一時 `GH_CONFIG_DIR` と `GH_TOKEN` を使い、既存の認証設定や永続 credential store を利用しない。

## PR に残す実測結果

秘密値や実環境の識別子を含めず、以下を記録する。

- Go、Git、`gh` のバージョンと OS/アーキテクチャ
- 各モードの実行結果、GitHub が返した拒否ステータス、token の有効期限
- Git clone/fetch/push、Issue 作成、Draft PR 作成の成否
- Ctrl-C/期限切れを実測した場合の結果。実施しなければ未確認と記載
- 制約、未実施項目、作成した検証 artifact の後片付け

## 公式資料

- [GitHub App JWT の生成](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-a-json-web-token-jwt-for-a-github-app)
- [Installation token の生成と repository/permission の制限](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-an-installation-access-token-for-a-github-app)
- [GitHub CLI の環境変数](https://cli.github.com/manual/gh_help_environment)
- [Git の GIT_ASKPASS](https://git-scm.com/docs/git)
