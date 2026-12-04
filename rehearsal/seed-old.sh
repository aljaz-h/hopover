#!/usr/bin/env bash
# Builds a realistic OLD server for a Hopover rehearsal. Run it ONLY on a
# throwaway VPS that you will destroy afterwards.
#
#   sudo ./seed-old.sh --i-am-on-a-throwaway-server
#
# It installs Docker and sqlite3 (distribution packages), creates two Compose
# projects (app: PostgreSQL + nginx + a locally built worker that keeps writing
# to PostgreSQL and SQLite; proxy: Nginx Proxy Manager), a plain `docker run`
# container, a cron backup job, and fake "canary" secrets. Nothing talks to an
# external service. It refuses to run twice or without the flag.
set -Eeuo pipefail

die() { echo "ERROR: $*" >&2; exit 1; }
[ "${1:-}" = "--i-am-on-a-throwaway-server" ] || die "this script installs software and starts containers. Run it only on a disposable VPS, with: $0 --i-am-on-a-throwaway-server"
[ "$(id -u)" = 0 ] || die "run as root"
[ ! -e /srv/rehearsal ] || die "/srv/rehearsal exists: already seeded (destroy the VPS and start fresh instead of re-running)"
. /etc/os-release; case "${ID:-}" in ubuntu|debian) ;; *) die "Ubuntu or Debian only";; esac

export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq docker.io docker-compose-v2 sqlite3 cron rsync curl openssl >/dev/null
systemctl enable --now docker cron >/dev/null 2>&1 || true

RAND="$(openssl rand -hex 6)"
DBPW="CanaryRehearsalDbPw${RAND}"
TOKEN="CanaryRehearsalApiToken${RAND}"
NOTE="rehearsal-canary-row-${RAND}"

mkdir -p /srv/rehearsal/app/site /srv/rehearsal/app/data /srv/rehearsal/app/worker \
         /srv/rehearsal/proxy/data /srv/rehearsal/proxy/letsencrypt /srv/backups

# ---- app project ----------------------------------------------------------------
cat >/srv/rehearsal/app/.env <<ENVEOF
DB_PASSWORD=${DBPW}
API_TOKEN=${TOKEN}
ENVEOF
chmod 600 /srv/rehearsal/app/.env

cat >/srv/rehearsal/app/docker-compose.yml <<'YML'
name: rehearsal
services:
  db:
    image: postgres:16
    restart: unless-stopped
    environment:
      POSTGRES_PASSWORD: ${DB_PASSWORD}
      POSTGRES_DB: appdb
    volumes:
      - pgdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U postgres -d appdb"]
      interval: 5s
      timeout: 3s
      retries: 20
  web:
    image: nginx:1.27-alpine
    restart: unless-stopped
    depends_on: [db]
    ports:
      - "127.0.0.1:8081:80"
    volumes:
      - ./site:/usr/share/nginx/html:ro
  worker:
    build: ./worker
    image: rehearsal-worker:local
    restart: unless-stopped
    depends_on:
      db:
        condition: service_healthy
    environment:
      DB_PASSWORD: ${DB_PASSWORD}
    volumes:
      - ./data:/data
volumes:
  pgdata: {}
YML

cat >/srv/rehearsal/app/worker/Dockerfile <<'DF'
FROM alpine:3.20
RUN apk add --no-cache sqlite postgresql16-client
COPY run.sh /run.sh
CMD ["sh", "/run.sh"]
DF

cat >/srv/rehearsal/app/worker/run.sh <<'SH'
#!/bin/sh
# Writes a heartbeat to SQLite (WAL mode) and PostgreSQL every 3 seconds, so a
# copy taken while the app runs is visibly different from a copy taken after it stopped.
sqlite3 /data/app.db "PRAGMA journal_mode=WAL; CREATE TABLE IF NOT EXISTS beats(ts TEXT);" >/dev/null
while true; do
  sqlite3 /data/app.db "INSERT INTO beats(ts) VALUES (datetime('now'));"
  PGPASSWORD="$DB_PASSWORD" psql -h db -U postgres -d appdb -qc "INSERT INTO beats(who) VALUES ('worker');" 2>/dev/null || true
  sleep 3
done
SH

echo "<h1>Hopover rehearsal site</h1>" >/srv/rehearsal/app/site/index.html
echo "static canary ${RAND}" >/srv/rehearsal/app/site/canary.txt

( cd /srv/rehearsal/app && docker compose up -d --build db )
echo "waiting for PostgreSQL..."
for _ in $(seq 1 60); do
  [ "$(docker inspect -f '{{.State.Health.Status}}' rehearsal-db-1 2>/dev/null)" = healthy ] && break
  sleep 2
done
docker exec rehearsal-db-1 psql -U postgres -d appdb -q -c "
  CREATE TABLE beats(ts timestamptz DEFAULT now(), who text);
  CREATE TABLE canary(id serial PRIMARY KEY, note text);
  INSERT INTO canary(note) VALUES ('${NOTE}');"
( cd /srv/rehearsal/app && docker compose up -d --build )

# ---- proxy project (Nginx Proxy Manager; admin UI on localhost only) -------------
cat >/srv/rehearsal/proxy/docker-compose.yml <<'YML'
name: rehearsal-proxy
services:
  npm:
    image: jc21/nginx-proxy-manager:2.11.3
    restart: unless-stopped
    ports:
      - "8080:80"
      - "8443:443"
      - "127.0.0.1:81:81"
    volumes:
      - ./data:/data
      - ./letsencrypt:/etc/letsencrypt
YML
( cd /srv/rehearsal/proxy && docker compose up -d )

# ---- a plain docker run container (Hopover must flag it for manual work) ---------
docker run -d --name legacy-redis --restart unless-stopped redis:7-alpine >/dev/null

# ---- cron backup job with dated output ----------------------------------------------
cat >/usr/local/bin/rehearsal-backup.sh <<'SH'
#!/bin/sh
docker exec rehearsal-db-1 pg_dump -U postgres appdb | gzip >"/srv/backups/appdb-$(date +%F).sql.gz"
SH
chmod 755 /usr/local/bin/rehearsal-backup.sh
echo '0 3 * * * root /usr/local/bin/rehearsal-backup.sh >> /var/log/rehearsal-backup.log 2>&1' >/etc/cron.d/rehearsal-backup
chmod 644 /etc/cron.d/rehearsal-backup
/usr/local/bin/rehearsal-backup.sh

# ---- what the checks need to know ------------------------------------------------------
cat >/root/rehearsal-expected.env <<EXP
CANARY_NOTE='${NOTE}'
SITE_SHA256='$(sha256sum /srv/rehearsal/app/site/canary.txt | cut -d' ' -f1)'
EXP
printf '%s\n%s\n%s\n' "${DBPW}" "${TOKEN}" "${NOTE}" >/root/rehearsal-canaries.txt
chmod 600 /root/rehearsal-expected.env /root/rehearsal-canaries.txt

cat <<MSG

Seeded. Containers:
$(docker ps --format '  {{.Names}}  {{.Status}}')

Next (see RUNBOOK.md):
  1. Optional but recommended: open Nginx Proxy Manager through an SSH tunnel
     (ssh -L 8181:127.0.0.1:81 root@THIS_SERVER, then http://127.0.0.1:8181), create its
     admin user, and add one proxy host (rehearsal.example.test -> THIS_SERVER_IP:8081).
  2. Copy /root/rehearsal-expected.env and /root/rehearsal-canaries.txt to your own computer.
  3. Build hopover and run the scan here.
MSG
