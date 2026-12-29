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