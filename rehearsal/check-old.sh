#!/usr/bin/env bash
# Run on the OLD rehearsal server AFTER `migrate.sh cutover` finished.
# Checks that cutover stopped the apps without deleting anything, and records the
# SQLite state that the new server must match.
#
#   sudo ./check-old.sh > old-counts.env      (copy old-counts.env to the new server)
set -uo pipefail
fail=0
ok()  { echo "PASS  $*" >&2; }
bad() { echo "FAIL  $*" >&2; fail=1; }

for c in rehearsal-web-1 rehearsal-worker-1 rehearsal-db-1 rehearsal-proxy-npm-1; do
  st="$(docker inspect -f '{{.State.Status}}' "$c" 2>/dev/null || echo missing)"
  case "$st" in
    exited) ok "$c is stopped but still exists" ;;
    missing) bad "$c was REMOVED: cutover must only stop containers" ;;
    *) bad "$c is $st: cutover should have stopped it" ;;
  esac
done
docker volume inspect rehearsal_pgdata >/dev/null 2>&1 && ok "volume rehearsal_pgdata still exists" || bad "volume rehearsal_pgdata is gone"
for p in /srv/rehearsal/app/docker-compose.yml /srv/rehearsal/app/.env /srv/rehearsal/app/data/app.db /srv/rehearsal/app/site/canary.txt /srv/backups; do
  [ -e "$p" ] && ok "$p still exists" || bad "$p is gone"
done
[ "$(docker inspect -f '{{.State.Status}}' legacy-redis 2>/dev/null)" = running ] && ok "legacy-redis (docker run, manual) was left alone" || bad "legacy-redis is not running: Hopover must not touch manual containers"
grep -q '^#hopover-disabled# 0 3' /etc/cron.d/rehearsal-backup && ok "backup cron line is disabled on the old server" || bad "backup cron line is not disabled"
[ "$(stat -c %a /usr/local/bin/rehearsal-backup.sh)" = 755 ] && ok "backup script itself untouched" || bad "backup script mode changed"

n="$(sqlite3 -readonly /srv/rehearsal/app/data/app.db 'select count(*) from beats;')"
echo "OLD_SQLITE_BEATS=$n"
ok "SQLite rows on the old server after the stop: $n"
exit $fail
