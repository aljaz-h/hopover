#!/usr/bin/env bash
# Run on the NEW rehearsal server after `migrate.sh cutover` (and again after enable-jobs).
#
#   sudo ./check-new.sh rehearsal-expected.env old-counts.env snapshot.env rehearsal-canaries.txt [FILE...]
#   sudo ./check-new.sh --after-rollback rehearsal-expected.env
#
# The first form is for after a cutover (run it again after a second cutover: it then also
# proves the restore did not double any rows). The second is for after `migrate.sh
# rollback-old`: it checks that the copies here were stopped and nothing here was deleted.
#
# Pass the report, selection, plan and migrate.sh as the extra files. The state
# directory and log are scanned automatically (the PostgreSQL dump is excluded: it
# contains the database, canary row included, by design).
set -uo pipefail
STATE="${HOPOVER_STATE:-/var/lib/hopover}"
fail=0
command -v sqlite3 >/dev/null 2>&1 || echo "NOTE  sqlite3 is not installed here: the SQLite checks below will FAIL for that reason (sudo apt-get install -y sqlite3). migrate.sh prepare installs it when a SQLite file is selected."
ok()  { echo "PASS  $*"; }
bad() { echo "FAIL  $*"; fail=1; }

# Container state, or "missing". (Newer Docker prints an empty line for a missing object, so do not compare that.)
cstate() { docker container inspect -f '{{.State.Status}}' "$1" 2>/dev/null | grep . || echo missing; }
if [ "${1:-}" = "--after-rollback" ]; then
  EXPECTED="${2:?usage: check-new.sh --after-rollback rehearsal-expected.env}"
  # shellcheck disable=SC1090
  . "$EXPECTED"
  for c in rehearsal-db-1 rehearsal-web-1 rehearsal-worker-1 rehearsal-proxy-npm-1; do
    st="$(cstate "$c")"
    case "$st" in
      exited) ok "$c is stopped (never two live copies)" ;;
      missing) bad "$c does not exist here" ;;
      *) bad "$c is $st on the new server after rollback" ;;
    esac
  done
  docker volume ls -q | grep -qx rehearsal_pgdata && ok "the new server's database volume was kept" || bad "the new server's database volume is gone"
  [ "$(sha256sum /srv/rehearsal/app/site/big.bin | cut -d' ' -f1)" = "$BIG_SHA256" ] && ok "large file kept here" || bad "large file missing or changed here"
  [ -s "$STATE/dumps/pg1.sql" ] && ok "the dump from the first cutover is kept" || bad "dump missing"
  for s in cut-final-sync start-restore-pg1 start-p1; do [ -e "$STATE/done/$s" ] && bad "step $s is still recorded: a second cutover would skip it" || ok "step $s is cleared (a second cutover redoes it)"; done
  # Jobs enabled here would run on both servers once the old one is back.
  [ -e /etc/cron.d/rehearsal-backup ] && bad "the backup cron job is still installed here (it would run on both servers)" || ok "no backup cron job installed here"
  if systemctl is-enabled rehearsal-sync.timer >/dev/null 2>&1 || systemctl is-active rehearsal-sync.timer >/dev/null 2>&1; then bad "rehearsal-sync.timer is still enabled or running here"; else ok "rehearsal-sync.timer is not enabled here"; fi
  [ -e /etc/cron.daily/rehearsal-cleanup ] && bad "the cron.daily script is still installed here" || ok "no cron.daily script installed here"
  [ -e "$STATE/done/copy-first" ] && ok "the first copy stays recorded" || bad "copy-first was cleared"
  exit $fail
fi

EXPECTED="${1:?expected env file}"; OLDCOUNTS="${2:?old counts file}"; SNAPSHOT="${3:?snapshot file}"; CANARIES="${4:?canaries file}"; shift 4
# shellcheck disable=SC1090
. "$EXPECTED"; . "$OLDCOUNTS"; . "$SNAPSHOT"

for c in rehearsal-db-1 rehearsal-web-1 rehearsal-worker-1 rehearsal-proxy-npm-1; do
  [ "$(cstate "$c")" = running ] && ok "$c is running" || bad "$c is not running"
done
[ "$(cstate legacy-redis)" = missing ] && ok "legacy-redis was not recreated (manual item)" || bad "legacy-redis exists: it should have been left for manual setup"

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
[ "$(sha256sum /srv/rehearsal/app/site/big.bin | cut -d' ' -f1)" = "$BIG_SHA256" ] && ok "large file identical (sha256)" || bad "large file differs"
[ "$(sha256sum /srv/rehearsal/app/site/late.bin 2>/dev/null | cut -d' ' -f1)" = "$LATE_SHA256" ] && ok "file written after the first copy arrived intact (sha256)" || bad "file written after the first copy is missing or differs"

# Fixed data sets: exact count and exact content, so a lost, changed or DOUBLED row is caught.
pgn="$(docker exec rehearsal-db-1 psql -U postgres -d appdb -tAc "select count(*) from items" 2>/dev/null | tr -d '[:space:]')"
[ "$pgn" = "$PG_ITEMS_COUNT" ] && ok "PostgreSQL items: exactly $PG_ITEMS_COUNT rows (none lost, none doubled)" || bad "PostgreSQL items: expected $PG_ITEMS_COUNT rows, found '${pgn:-none}'"
got="$(docker exec rehearsal-db-1 psql -U postgres -d appdb -tAc "select id||','||v from items order by id" 2>/dev/null | sha256sum | cut -d' ' -f1)"
[ "$got" = "$PG_ITEMS_SHA256" ] && ok "PostgreSQL items: content identical (sha256)" || bad "PostgreSQL items: content differs"
sqn="$(sqlite3 -readonly /srv/rehearsal/app/data/app.db 'select count(*) from items;')"
[ "$sqn" = "$SQLITE_ITEMS_COUNT" ] && ok "SQLite items: exactly $SQLITE_ITEMS_COUNT rows" || bad "SQLite items: expected $SQLITE_ITEMS_COUNT rows, found '$sqn'"
got="$(sqlite3 -readonly /srv/rehearsal/app/data/app.db "select id||','||v from items order by id" | sha256sum | cut -d' ' -f1)"
[ "$got" = "$SQLITE_ITEMS_SHA256" ] && ok "SQLite items: content identical (sha256)" || bad "SQLite items: content differs"
pgb="$(docker exec rehearsal-db-1 psql -U postgres -d appdb -tAc "select count(*) from beats" 2>/dev/null | tr -d '[:space:]')"
[ -n "$pgb" ] && [ "$pgb" -ge "$OLD_PG_BEATS_BEFORE" ] && ok "PostgreSQL has every heartbeat row seen before cutover ($OLD_PG_BEATS_BEFORE, now $pgb)" || bad "PostgreSQL heartbeat rows: $OLD_PG_BEATS_BEFORE before cutover, ${pgb:-none} now"
sqb="$(sqlite3 -readonly /srv/rehearsal/app/data/app.db 'select count(*) from beats;')"
[ "$sqb" -ge "$OLD_SQLITE_BEATS_BEFORE" ] && ok "SQLite has every heartbeat row seen before cutover ($OLD_SQLITE_BEATS_BEFORE, now $sqb)" || bad "SQLite heartbeat rows: $OLD_SQLITE_BEATS_BEFORE before cutover, $sqb now"
[ "$(stat -c %a /srv/rehearsal/app/.env)" = 600 ] && ok ".env kept its mode 600" || bad ".env mode changed"
[ "$(sqlite3 -readonly /srv/rehearsal/app/data/app.db 'PRAGMA integrity_check;')" = ok ] && ok "SQLite integrity ok" || bad "SQLite integrity check failed"
now="$(sqlite3 -readonly /srv/rehearsal/app/data/app.db 'select count(*) from beats;')"
[ "$now" -ge "$OLD_SQLITE_BEATS" ] && ok "SQLite has every row the old server had after the stop ($OLD_SQLITE_BEATS, now $now)" || bad "SQLite lost rows: old $OLD_SQLITE_BEATS, new $now"
curl -fsS http://127.0.0.1:8081/canary.txt >/dev/null && ok "web serves the copied site" || bad "web does not answer on 127.0.0.1:8081"

# Jobs: not enabled until enable-jobs.
[ -d /srv/backups ] && ok "the backup folder /srv/backups exists here (the backup job needs it)" || bad "/srv/backups is missing here: the backup job has nowhere to write"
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
