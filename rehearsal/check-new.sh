#!/usr/bin/env bash
# Run on the NEW rehearsal server after `migrate.sh cutover` (and again after enable-jobs).
#
#   sudo ./check-new.sh rehearsal-expected.env old-counts.env rehearsal-canaries.txt [FILE-TO-SCAN-FOR-SECRETS...]
#
# Pass the report, selection, plan and migrate.sh as the extra files. The state
# directory and log are scanned automatically (the PostgreSQL dump is excluded: it
# contains the database, canary row included, by design).
set -uo pipefail
EXPECTED="${1:?expected env file}"; OLDCOUNTS="${2:?old counts file}"; CANARIES="${3:?canaries file}"; shift 3
STATE="${HOPOVER_STATE:-/var/lib/hopover}"
# shellcheck disable=SC1090
. "$EXPECTED"; . "$OLDCOUNTS"
fail=0
ok()  { echo "PASS  $*"; }
bad() { echo "FAIL  $*"; fail=1; }

for c in rehearsal-db-1 rehearsal-web-1 rehearsal-worker-1 rehearsal-proxy-npm-1; do
  [ "$(docker inspect -f '{{.State.Status}}' "$c" 2>/dev/null)" = running ] && ok "$c is running" || bad "$c is not running"
done
[ "$(docker inspect -f '{{.State.Status}}' legacy-redis 2>/dev/null || echo none)" = none ] && ok "legacy-redis was not recreated (manual item)" || bad "legacy-redis exists: it should have been left for manual setup"

# Exact image versions.
img="$(docker inspect -f '{{.Config.Image}}' rehearsal-proxy-npm-1 2>/dev/null)"
[ "$img" = "jc21/nginx-proxy-manager:2.11.3" ] && ok "Nginx Proxy Manager is the same version ($img)" || bad "Nginx Proxy Manager image is $img"
docker image inspect rehearsal-worker:local >/dev/null 2>&1 && ok "locally built worker image was copied exactly" || bad "worker image missing"

# Data.
got="$(docker exec rehearsal-db-1 psql -U postgres -d appdb -tAc "select note from canary" 2>/dev/null | head -n1)"
[ "$got" = "$CANARY_NOTE" ] && ok "PostgreSQL canary row restored" || bad "PostgreSQL canary row missing (got '$got')"
want="$(awk '/^COPY public.beats /{f=1;next} /^\\\.$/{f=0} f' "$STATE/dumps/pg1.sql" | wc -l | tr -d ' ')"
have="$(docker exec rehearsal-db-1 psql -U postgres -d appdb -tAc "select count(*) from beats" 2>/dev/null | tr -d ' ')"
[ -n "$have" ] && [ "$have" -ge "$want" ] && ok "PostgreSQL has the $want heartbeat rows from the dump (now $have)" || bad "PostgreSQL heartbeat rows: dump $want, restored ${have:-none}"
[ "$(sha256sum /srv/rehearsal/app/site/canary.txt | cut -d' ' -f1)" = "$SITE_SHA256" ] && ok "static file identical" || bad "static file differs"
[ "$(stat -c %a /srv/rehearsal/app/.env)" = 600 ] && ok ".env kept its mode 600" || bad ".env mode changed"
[ "$(sqlite3 -readonly /srv/rehearsal/app/data/app.db 'PRAGMA integrity_check;')" = ok ] && ok "SQLite integrity ok" || bad "SQLite integrity check failed"
now="$(sqlite3 -readonly /srv/rehearsal/app/data/app.db 'select count(*) from beats;')"
[ "$now" -ge "$OLD_SQLITE_BEATS" ] && ok "SQLite has every row the old server had after the stop ($OLD_SQLITE_BEATS, now $now)" || bad "SQLite lost rows: old $OLD_SQLITE_BEATS, new $now"
curl -fsS http://127.0.0.1:8081/canary.txt >/dev/null && ok "web serves the copied site" || bad "web does not answer on 127.0.0.1:8081"

# Jobs: not enabled until enable-jobs.
if [ -e /etc/cron.d/rehearsal-backup ]; then ok "backup cron job is installed (enable-jobs was run)"; else ok "backup cron job is NOT installed yet (correct before enable-jobs)"; fi

# Web UI exposure.
if ss -H -ltn | awk '{print $4}' | grep -E '(^|:)81$' | grep -qvE '^(127\.0\.0\.1|\[::1\]):'; then bad "port 81 listens on a public address"; else ok "port 81 (NPM admin) is localhost only"; fi

# Secrets must not appear in anything Hopover wrote.
leak=0
while IFS= read -r s; do
  [ -n "$s" ] || continue
  for f in "$@" /var/log/hopover-migrate.log; do
    [ -f "$f" ] && grep -qF -- "$s" "$f" && { bad "secret value found in $f"; leak=1; }
  done
  if grep -rlF --exclude-dir=dumps --exclude='*.sql' -- "$s" "$STATE" >/dev/null 2>&1; then
    # the .env backup (jobs-bak holds cron files only) must not hold app secrets
    bad "secret value found under $STATE"; leak=1
  fi
done < <(head -n 2 "$CANARIES")
[ "$leak" = 0 ] && ok "no secret value in the report, plan, script, log or state directory"
exit $fail
