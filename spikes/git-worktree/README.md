# Git worktree隔離probe（Issue #8）

このspikeは、合成bare repository・専用clone・一時linked worktreeだけを使い、作業ファイルと共有Git metadataの境界を調べる。製品用workspace管理機構ではない。ホストのGit config、credential、hooks、既存repositoryは読み込まない。cloneはローカルの合成bare repositoryから作成し、認証・外部通信・sudo・依存導入・環境設定変更を行わない。

## 実行

Linux上でPython 3、Git、bubblewrapが既に利用可能な場合、repository rootから実行する。

    python3 -m unittest discover -s spikes/git-worktree -v

各試験は `/tmp` の新規fixtureだけを使う。bubblewrapはuser・pid・network namespaceを分離し、`/usr`・`/lib`・`/lib64`をread-onlyで公開する。環境変数をclearして合成の最小値だけを再設定し、HOMEと`/tmp`は一時領域、Git configは無効化、worktreeひとつと指定したmetadataだけをbindする。Git remote、外部socket、ホストHOME、利用者repositoryはsandbox内に公開しない。

## 観測項目

- linked worktreeの作業ファイルとHEAD/admin directoryは別だが、common directory、config、objects、refs、hooksは共有される。
- 第二worktreeの作業パスをbindしないsandboxでも、そのworktreeでcommitした合成markerを共有object database経由で読むことができる。直接のパスアクセスとは別の経路である。
- local bare repositoryから作成した独立cloneは `--no-hardlinks` を指定し、object databaseのパスに加えてobject fileのdevice/inode集合に物理共有がないことを確認する。それでもclone時に取得したdesign branchのobjectは読めるため、独立cloneは取得済み内容そのものの機密分離を意味しない。
- read-only review viewではGit statusと共有objectの読取り、sandbox内一時領域への書込みができ、review worktreeへの書込みは拒否される。拒否を確認した実際の書込み対象パスが存在しないこともホスト側で確認する。
- common metadataをread-onlyにすると、通常のGit更新に必要なobject書込みが拒否される。writeを許可した試験では合成pre-commit hookが実行され、共有metadataへmarkerを書ける一方、bindしていない別worktreeの作業ファイルには書けない。
- 同一branchを競合して追加した場合のGitのロック結果、activeな合成`index.lock`中のadd拒否とlock保持、locked worktreeのremove拒否、プロセス終了後もstaged差分が再読込できること、未コミット差分があるworktreeのremove拒否と差分保持を確認する。

これらはGitとbubblewrapの合成fixture上の観測であり、悪意あるhookの一般的な封じ込め、rootや別UIDからの防御、製品のworkspace運用を証明しない。linked worktreeの共通metadataをwrite可能に公開すれば、そこに置かれたconfig・hook・refs・objectsが他worktreeへ影響し得る。read-only metadataはレビュー用途に向くが、add/commit等の通常操作を成立させない。許可範囲を狭めたGit操作とread-only reviewを分ける設計、または独立clone方式との比較が必要である。

## 判定と撤去

全テストが通る場合でも、判定できるのは上記の局所的な境界だけである。bubblewrapがない、user/network namespaceを作れない、またはbubblewrap mountが失敗した場合は、その隔離項目を**未実施**とし、ローカルGit結果で代用しない。namespaceやmountを弱めて再試行しない。

tearDownは自分が作った `/tmp/ordior-issue8-*` の直下に限って確認・削除する。初期化途中で必須fixtureが揃わない場合、Git状態の取得失敗、root外を指すworktreeやGit metadata参照、symlink、理由付き・理由なしのworktree lock、Git `*.lock`、seed/clone/independent clone/worktreeの未コミット差分がある場合はfixture全体を削除せず保持する。cleanupを保留した場合は `fixture_cleanup=retained path=<fixtureの絶対パス>` を出す。削除成功はrootが実際に消えたことを確認してから `fixture_cleanup=removed` と報告する。初期化途中でGit状態を確認できない場合も削除せず保持する。

テストはactiveな合成lockのowner終了後に、そのテスト自身が作成したlockだけを明示的に撤去する。Gitの強制削除、active lockの削除、差分の破棄による自動回収はしない。保持されたfixtureは表示された個別パスの内容を人間が確認してから撤去する。

## 未確認と後続判断

- 複数の異なるOS・Git/bubblewrapバージョン、ARM64では未確認。
- 実際の利用者repository、実credential、実hook、remote fetch/pushは対象外。
- linked worktreeを製品で使う場合は、共通metadataへの必要書込みと信頼境界を別途設計する。制限下で必要操作が成立しない場合は独立clone方式と比較し、隔離を緩めない。
- 検証に必要なGitメタデータとコマンドごとの書込み範囲、並行作成時の再開・回収方針を、製品用実装の前に人間が決める。
