# mongodb-gachi-backup

GROWI の MongoDB を `mongodump --out` でダンプし、内容ハッシュで差分がある場合のみ `tar` + `zstd` で高圧縮して Cloudflare R2 へアップロードする単発実行型のバックアップツール。

- 差分なしの場合は R2 へ一切アクセスしません（GET / HEAD / LIST なし）。ストレージ容量とリクエスト数をケチります。
- アップロード操作は PUT / マルチパートアップロードのみ（list / prune / delete は実装しません）。世代管理は R2 バケットのライフサイクルルールで行います。
- 失敗時は非ゼロ終了し、`state.json` を更新しません。次回実行で再試行されます。
- 実行時は `STATE_DIR/mongodb-gachi-backup.lock` の排他ロックを取得し、多重実行を防止します。

## 動作要件 / 同梱バージョン

- MongoDB `8.2`（ReplicaSet `rs0` 等）
- 同梱ツール（`debian:trixie-slim` ステージから必要 `.so` とともに収集）:
  - MongoDB Database Tools `100.20.1`（`debian13` ビルド、`mongodump` / `mongorestore`）
  - `zstd`（v1.5.7）/ `tar`（GNU tar 1.35）

## 処理フローと `state.json`

1. 環境変数を検証し、`STATE_DIR/mongodb-gachi-backup.lock` で排他ロックを取得する
2. `WORK_DIR` 配下に一時ディレクトリを作成する（成功・失敗にかかわらず終了時に削除）
3. `mongodump --uri ... --db ... --out <tmp>/dump` を直接実行する（シェル非経由、`MONGODB_EXCLUDE_COLLECTIONS` 指定時は `--excludeCollection` を付与）
4. `<tmp>/dump` 配下の通常ファイルを相対パス順にソートし、長さプレフィックス付きでパスと内容を SHA-256 へ投入する（タイムスタンプ・所有者・権限は無視）
5. `STATE_DIR/state.json` と `contentHash`・`dumpOptions`・前回アップロード完了状態が一致すれば **R2 へ一切アクセスせず終了** する。
    ただし `FORCE_UPLOAD_INTERVAL_DAYS` が設定されており、`lastUploadedAt` から指定日数以上経過している場合は内容不変でも再アップロードする
6. 差分あり（または初回）の場合、`tar --sort=name` と `zstd -19 --long=27` で `backup-YYYYMMDDHHMMSS.tar.zst` を生成し、最小サイズ検証と圧縮ファイルの SHA-256 記録を行う
7. AWS SDK for Go v2（`transfermanager`、`region=auto`、`UsePathStyle=true`）で `s3://<bucket>/<prefix>/backup-YYYYMMDDHHMMSS.tar.zst` へ PUT / マルチパートアップロードする
8. アップロード成功後に限り、`state.json` を一時ファイル書き込み + `fsync` + `rename` でアトミック更新する

ログはすべて標準エラー出力へ構造化テキスト（`slog`）で出力され、アップロード時は `backup uploaded`（`reason` に `initial` / `changed` / `options_changed` / `forced_interval`）、無変更スキップ時は `backup skipped: no changes detected` として記録されます。`WEBHOOK_URL` が設定されている場合のみ、失敗時に JSON POST で通知します（通知自体の失敗は警告ログに残し、元の終了コード・エラーは維持します）。

```json
{
  "version": 1,
  "contentHash": "<sha256 hex>",
  "lastUploadedKey": "backups/backup-20260101030000.tar.zst",
  "lastUploadedAt": "2026-01-01T03:00:00+09:00",
  "dumpOptions": ["--db", "growi", "--excludeCollection", "sessions"]
}
```

## 環境変数

| 変数 | 必須 | 既定値 | 説明 |
| --- | --- | --- | --- |
| `MONGODB_URI` | ○ | | 接続先 URI（`mongodb://` または `mongodb+srv://`） |
| `MONGODB_DB` | ○ | | バックアップ対象 DB 名（例: `growi`） |
| `MONGODB_EXCLUDE_COLLECTIONS` | | | 除外コレクション（カンマ区切り、例: `sessions`） |
| `R2_ENDPOINT_URL` | ○ | | R2 S3 互換エンドポイント（例: `https://<ACCOUNT_ID>.r2.cloudflarestorage.com`） |
| `R2_BUCKET` | ○ | | R2 バケット名 |
| `R2_PREFIX` | | | オブジェクトキーのプレフィックス（例: `backups`） |
| `R2_REGION` | | `auto` | S3 リージョン（R2 では `auto`） |
| `R2_ACCESS_KEY_ID` | ○ | | R2 API トークンのアクセスキー ID |
| `R2_SECRET_ACCESS_KEY` | ○ | | R2 API トークンのシークレットアクセスキー |
| `STATE_DIR` | | `/state` | `state.json` とロックファイルの保存先 |
| `WORK_DIR` | | `/work` | ダンプ・圧縮用の一時作業領域（終了時に自動削除） |
| `TZ` | | `Asia/Tokyo` | ファイル名・記録時刻のタイムゾーン |
| `ZSTD_LEVEL` | | `19` | `zstd` 圧縮レベル（1〜22） |
| `ZSTD_LONG` | | `27` | `zstd --long` ウィンドウ指定（0 で無効、10〜31。`27` は 128 MB ウィンドウ） |
| `MIN_ARCHIVE_BYTES` | | `32` | 圧縮ファイルの最小許容サイズ（バイト） |
| `FORCE_UPLOAD_INTERVAL_DAYS` | | `0`（無効） | 前回アップロードから指定日数以上経過していれば、内容不変でも強制再アップロード（0 以上の整数。R2 ライフサイクル有効時は必須推奨、例: 保持 30 日なら `7`） |
| `WEBHOOK_URL` | | （無効） | バックアップ失敗時に JSON POST する Webhook URL（`http://` または `https://`） |

## ビルドとテスト

```bash
go vet ./...
go test -race -count=1 ./...
docker build -t mongodb-gachi-backup:test .
```

`mongo:8.2`（ReplicaSet `rs0`）を使った結合テスト（決定性・スキップ時 0 リクエスト・除外コレクション・失敗時の `state.json` 保護・リストア検証）は `integration` ビルドタグで実行できます:

```bash
cleanup() { docker rm -f mgb-test-mongo >/dev/null 2>&1 || true; }
trap cleanup EXIT

docker run -d --name mgb-test-mongo --network host \
  mongo:8.2 mongod --replSet rs0 --bind_ip 127.0.0.1 --port 27099
# ping 応答後に ReplicaSet を初期化
docker exec mgb-test-mongo mongosh --port 27099 --quiet \
  --eval 'rs.initiate({_id: "rs0", members: [{_id: 0, host: "127.0.0.1:27099"}]})'

BACKUP_IMAGE=mongodb-gachi-backup:test \
MONGO_CONTAINER=mgb-test-mongo \
MONGO_PORT=27099 \
MONGO_URI='mongodb://127.0.0.1:27099/growi?replicaSet=rs0&directConnection=true&readPreference=primary' \
go test -tags=integration -v -count=1 .
```

## 単発実行例（Docker Compose）

`compose.example.yml` のように `profiles: ["backup"]` を指定し、通常の `docker compose up -d` からは分離して単発実行します。

```bash
docker compose run --rm backup
```

> 実行ユーザーは `nonroot:nonroot`（UID/GID `65532:65532`）です。新規の Docker 名前付きボリュームを使う場合はイメージ側の `/state`・`/work` の所有者がそのまま引き継がれるため追加設定は不要です。ホストディレクトリをバインドマウントする場合は、UID/GID `65532` が書き込める権限にしてください。

## Cloudflare R2 ライフサイクルルール設定

古い世代の削除はツールではなく R2 バケットのライフサイクルルールで行います。

1. 対象バケットの Settings → Object lifecycle rules でルールを追加する。
2. プレフィックス（例: `backups/`）と保持日数（例: `30` 日）を指定して期限切れオブジェクトを自動削除する。
3. **重要**: 長期間 GROWI に変更がなくても R2 からバックアップが消えないよう、`FORCE_UPLOAD_INTERVAL_DAYS` を保持日数より十分短い値（例: 保持 30 日なら `7`）に設定する。
4. API トークンは対象バケットの Object Read & Write（または書き込みに最小限必要な権限）に限定して発行する。

## リストア手順

出力形式は `backup-YYYYMMDDHHMMSS.tar.zst`（中身は `dump/<db>/*.bson` と `*.metadata.json`）であり、標準ツールのみで復元できます。

1. R2 から対象の `backup-YYYYMMDDHHMMSS.tar.zst` を取得する。
2. 展開する:

   ```bash
   zstd -dc backup-20260101030000.tar.zst | tar -xf -
   ```

3. 検証用 MongoDB（本番とは別 DB 名または別コンテナ）へ投入して確認する:

   ```bash
   mongorestore \
     --uri "mongodb://localhost:27017/?replicaSet=rs0" \
     --nsFrom "growi.*" \
     --nsTo "growi_restore_test.*" \
     ./dump
   ```

4. 検証用 DB で GROWI を起動し、ページ本文・添付ファイル（GridFS）・ログインを確認する。
5. 本番へ復元する場合は GROWI を停止した上で、対象 DB を復元し、GROWI を再起動する:

   ```bash
   mongorestore \
     --uri "mongodb://mongo:27017/?replicaSet=rs0" \
     --drop \
     --db growi \
     ./dump/growi
   ```
