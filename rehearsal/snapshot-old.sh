#!/usr/bin/env bash
# Run on the OLD rehearsal server after the first copy and right BEFORE `migrate.sh cutover`
# (apps still running). It does two things:
#
#  1. records how many heartbeat rows exist now; after cutover the new server must have at
#     least that many (rows written between this snapshot and the stop are allowed to be extra);
#  2. writes a file of random data (default 200 MiB) into the app's folder if it is not there
#     yet, and records its checksum. It appears AFTER the first copy, so the final sync of
#     cutover has real work to do, which gives the interrupt test a window.
#
# It only queries and adds that one file; nothing is changed or removed.
#
#   sudo ./snapshot-old.sh > snapshot.env      (copy snapshot.env to the new server)
set -uo pipefail
LATE=/srv/rehearsal/app/site/late.bin
pg="$(docker exec rehearsal-db-1 psql -U postgres -d appdb -tAc 'select count(*) from beats' 2>/dev/null | tr -d '[:space:]')"
sq="$(sqlite3 -readonly /srv/rehearsal/app/data/app.db 'select count(*) from beats;' 2>/dev/null | tr -d '[:space:]')"
[ -n "$pg" ] && [ -n "$sq" ] || { echo "cannot read the heartbeat tables: are the apps running?" >&2; exit 1; }
if [ ! -e "$LATE" ]; then
  mb="${REHEARSAL_LATE_MB:-200}"
  echo "writing a $mb MiB file that the first copy did not see..." >&2
  head -c "$((mb * 1024 * 1024))" /dev/urandom >"$LATE"
fi
echo "OLD_PG_BEATS_BEFORE=$pg"
echo "OLD_SQLITE_BEATS_BEFORE=$sq"
echo "LATE_SHA256=$(sha256sum "$LATE" | cut -d' ' -f1)"
echo "snapshot: PostgreSQL $pg heartbeat rows, SQLite $sq, late file recorded" >&2
