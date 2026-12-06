#!/usr/bin/env bash
# Checks on the OLD rehearsal server. Read-only.
#
#   After cutover:   sudo ./check-old.sh > old-counts.env        (copy old-counts.env to the new server)
#   After rollback:  sudo ./check-old.sh --after-rollback rehearsal-expected.env
#
# After cutover it checks that the apps were stopped without anything being deleted and the
# three kinds of job were disabled. After rollback it checks that everything is back exactly
# as seeded: containers running, the cron file byte-identical, the timer enabled, the script
# executable again, and every fixed data set unchanged.
set -uo pipefail
fail=0
ok()  { echo "PASS  $*" >&2; }
bad() { echo "FAIL  $*" >&2; fail=1; }

MODE=cutover
if [ "${1:-}" = "--after-rollback" ]; then
  MODE=rollback; EXPECTED="${2:?usage: check-old.sh --after-rollback rehearsal-expected.env}"
  # shellcheck disable=SC1090
  . "$EXPECTED"
fi
state() { docker container inspect -f '{{.State.Status}}' "$1" 2>/dev/null | grep . || echo missing; }

# Nothing may ever be deleted on the old server, in either mode.
docker volume inspect rehearsal_pgdata >/dev/null 2>&1 && ok "volume rehearsal_pgdata still exists" || bad "volume rehearsal_pgdata is gone"
for p in /srv/rehearsal/app/docker-compose.yml /srv/rehearsal/app/.env /srv/rehearsal/app/data/app.db /srv/rehearsal/app/site/canary.txt /srv/rehearsal/app/site/big.bin /srv/backups /usr/local/bin/rehearsal-backup.sh /etc/systemd/system/rehearsal-sync.timer; do
  [ -e "$p" ] && ok "$p still exists" || bad "$p is gone"
done
for c in rehearsal-web-1 rehearsal-worker-1 rehearsal-db-1 rehearsal-proxy-npm-1; do
  [ "$(state "$c")" = missing ] && bad "$c was REMOVED: Hopover must only stop containers"
done
[ "$(state legacy-redis)" = running ] && ok "legacy-redis (docker run, manual) was left alone" || bad "legacy-redis is not running: Hopover must not touch manual containers"

if [ "$MODE" = cutover ]; then
  for c in rehearsal-web-1 rehearsal-worker-1 rehearsal-db-1 rehearsal-proxy-npm-1; do
    [ "$(state "$c")" = exited ] && ok "$c is stopped but still exists" || bad "$c is $(state "$c"): cutover should have stopped it"
  done
  grep -q '^#hopover-disabled# 0 3' /etc/cron.d/rehearsal-backup && ok "cron line is disabled (commented out, not removed)" || bad "cron line is not disabled"
  [ "$(systemctl is-enabled rehearsal-sync.timer 2>/dev/null)" = disabled ] && ok "systemd timer is disabled" || bad "systemd timer is still enabled"
  [ "$(stat -c %a /etc/cron.daily/rehearsal-cleanup)" = 644 ] && ok "cron.daily script is no longer executable (mode 644)" || bad "cron.daily script mode is $(stat -c %a /etc/cron.daily/rehearsal-cleanup)"
  [ "$(stat -c %a /usr/local/bin/rehearsal-backup.sh)" = 755 ] && ok "backup script itself untouched" || bad "backup script mode changed"
  n="$(sqlite3 -readonly /srv/rehearsal/app/data/app.db 'select count(*) from beats;')"
  echo "OLD_SQLITE_BEATS=$n"
  ok "SQLite heartbeat rows on the old server after the stop: $n"
  exit $fail
fi

# ---- after rollback --------------------------------------------------------------------
for c in rehearsal-web-1 rehearsal-worker-1 rehearsal-db-1 rehearsal-proxy-npm-1; do
  [ "$(state "$c")" = running ] && ok "$c is running again" || bad "$c is $(state "$c") after rollback"
done
[ "$(sha256sum /etc/cron.d/rehearsal-backup | cut -d' ' -f1)" = "$CRON_SHA256" ] && ok "cron file is byte-identical to the seeded one" || bad "cron file differs from the seeded one"
[ "$(systemctl is-enabled rehearsal-sync.timer 2>/dev/null)" = enabled ] && ok "systemd timer is enabled again" || bad "systemd timer is not enabled again"
[ "$(systemctl is-active rehearsal-sync.timer 2>/dev/null)" = active ] && ok "systemd timer is active again" || bad "systemd timer is not active"
[ "$(stat -c %a /etc/cron.daily/rehearsal-cleanup)" = "$CLEANUP_MODE" ] && ok "cron.daily script is executable again (mode $CLEANUP_MODE)" || bad "cron.daily script mode is $(stat -c %a /etc/cron.daily/rehearsal-cleanup), expected $CLEANUP_MODE"
[ "$(sha256sum /srv/rehearsal/app/site/canary.txt | cut -d' ' -f1)" = "$SITE_SHA256" ] && ok "static file unchanged" || bad "static file changed on the old server"
[ "$(sha256sum /srv/rehearsal/app/site/big.bin | cut -d' ' -f1)" = "$BIG_SHA256" ] && ok "large file unchanged" || bad "large file changed on the old server"
for _ in $(seq 1 30); do docker exec rehearsal-db-1 pg_isready -U postgres -d appdb >/dev/null 2>&1 && break; sleep 2; done
got="$(docker exec rehearsal-db-1 psql -U postgres -d appdb -tAc "select id||','||v from items order by id" 2>/dev/null | sha256sum | cut -d' ' -f1)"
[ "$got" = "$PG_ITEMS_SHA256" ] && ok "PostgreSQL fixed data set unchanged on the old server" || bad "PostgreSQL fixed data set differs on the old server"
got="$(sqlite3 -readonly /srv/rehearsal/app/data/app.db "select id||','||v from items order by id" | sha256sum | cut -d' ' -f1)"
[ "$got" = "$SQLITE_ITEMS_SHA256" ] && ok "SQLite fixed data set unchanged on the old server" || bad "SQLite fixed data set differs on the old server"
[ "$(sqlite3 -readonly /srv/rehearsal/app/data/app.db 'PRAGMA integrity_check;')" = ok ] && ok "SQLite integrity ok on the old server" || bad "SQLite integrity check failed on the old server"
exit $fail
