#!/bin/bash
# dumps the app1 database and pushes it offsite
export PGPASSWORD=canarysecret123
DATE=$(date +%F)
OUT=/srv/backups/db-$DATE.sql.gz
docker exec app1-db-1 pg_dump -U app app | gzip > "$OUT"
rclone --config /root/.config/rclone/rclone.conf copy "$OUT" b2:mybucket/db
