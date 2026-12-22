# ---- Hopover runtime (identical in every generated script) ------------------
# Tracing is never enabled and no secret is handled: this script only moves files and runs
# docker. Secrets inside .env files and databases are copied, never printed.
STATE="${HOPOVER_STATE:-/var/lib/hopover}"
LOG="${HOPOVER_LOG:-/var/log/hopover-migrate.log}"
ASSUME_YES=0
CURRENT_STEP=""
# Keep the real terminal on fd 3: a step may redirect its own output to a log file, and bash runs a
# signal handler while that redirect is still in force, which would hide the explanation.
exec 3>&1

umask 077
# event KIND ID [DETAIL]: one tab-separated line in $STATE/events.log for `hopover watch`.
event() { printf '%s\t%s\t%s\t%s\n' "$(date -u +%FT%TZ)" "$1" "$2" "$(printf '%s' "${3:-}" | tr '\t\n\r' '   ' | cut -c1-300)" >>"$STATE/events.log" 2>/dev/null || true; }
log()  { local m; m="$(date -u +%H:%M:%S) $*"; printf '%s\n' "$m"; printf '%s\n' "$m" >>"$LOG" 2>/dev/null || true; }
warn() { log "WARNING: $*"; }
die()  { log "ERROR: $*"; if [ -n "${CURRENT_STEP:-}" ]; then event fail "$CURRENT_STEP" "$(printf %s "$*" | cut -c1-120)"; fi; exit 1; }

on_error() {
  local code=$?
  trap - ERR
  if [ -n "$CURRENT_STEP" ]; then
    event fail "$CURRENT_STEP" "exit $code"
    {
      log "FAILED at step '$CURRENT_STEP' (exit $code). Nothing on the old server was deleted."
      log "Fix the cause and run the same command again: finished steps are skipped and this one is retried."
    } >&3
  fi
  exit "$code"
}
trap on_error ERR

# Ctrl-C, kill or a closed terminal in the middle of a step: say so, record it for
# `hopover watch`, and leave the step unrecorded so the same command resumes it.
on_signal() {
  trap - ERR INT TERM HUP
  if [ -n "$CURRENT_STEP" ]; then
    event fail "$CURRENT_STEP" "interrupted ($1)"
    {
      log "INTERRUPTED at step '$CURRENT_STEP' ($1). It is not recorded as done; nothing on the old server was deleted."
      log "Run the same command again to resume. To put the old server back as it was, run: rollback-old"
    } >&3
  else
    log "interrupted ($1)" >&3
  fi
  exit 130
}
trap 'on_signal INT' INT
trap 'on_signal TERM' TERM
trap 'on_signal HUP' HUP

init_state() {
  mkdir -p "$STATE/done" "$STATE/dumps" "$STATE/jobs-bak" "$STATE/jobs-pending" "$STATE/logs"
  chmod 700 "$STATE" "$STATE/dumps" "$STATE/jobs-bak" "$STATE/jobs-pending" "$STATE/logs"
  : >>"$LOG"; chmod 600 "$LOG" 2>/dev/null || true
  steps_manifest >"$STATE/steps.tsv"
  plan_manifest >"$STATE/plan.tsv"
  printf '{"old_sudo":%s,"log":"%s","script":"%s"}\n' "$OLD_SUDO" "$LOG" "$(printf '%s' "$0" | tr -cd 'A-Za-z0-9_./-')" >"$STATE/pairing.json"
}

# One run at a time: a second cutover started by mistake must not stop anything twice.
acquire_run() {
  local pid
  if [ -f "$STATE/run.pid" ]; then
    pid="$(cat "$STATE/run.pid" 2>/dev/null)"
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then die "another run of this script is active (pid $pid). If you are sure it is not, delete $STATE/run.pid"; fi
  fi
  echo "$$" >"$STATE/run.pid"
  RUN_ID="$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')"
  mkdir -p "$STATE/approvals"; chmod 700 "$STATE/approvals"
  find "$STATE/approvals" -type f -delete 2>/dev/null || true
  rm -f "$STATE/approval-request.json"
  printf '%s\n' "$RUN_ID" >"$STATE/run.id"
  trap 'rm -f "$STATE/run.pid" "$STATE/run.id" "$STATE/approval-request.json"' EXIT
}

# run_step ID DESCRIPTION FUNCTION: runs once, then is skipped on re-runs.
run_step() {
  local id="$1" desc="$2" fn="$3"
  if [ -e "$STATE/done/$id" ]; then log "skip   $id (already done)"; event skip "$id"; return 0; fi
  log "start  $id: $desc"
  CURRENT_STEP="$id"
  event start "$id" "$desc"
  "$fn"
  CURRENT_STEP=""
  date -u +%FT%TZ >"$STATE/done/$id"
  event done "$id"
  log "done   $id"
}

# check ok|bad|skip|note TEXT: one result of the verification, in the log and in checks.tsv for the
# page. "bad" makes the verification fail (step_verify's own variable); "skip" says what was not checked.
check() {
  printf '%s\t%s\n' "$1" "${2//[$'\t\r\n']/ }" >>"$STATE/checks.tsv"   # one line each, whatever a file is called
  case "$1" in
    ok) log "ok     $2";;
    bad) warn "$2"; bad=1;;
    skip) warn "not checked: $2";;
    *) warn "$2";;
  esac
}

# confirm TEXT [ID]: asks in the terminal. For the questions that name an ID (cutover, start) the
# page may answer too: the request carries this run's ID and a fresh code for this one question;
# only a file for exactly that run, question and code counts, and it is removed when used.
confirm() {
  [ "$ASSUME_YES" = 1 ] && return 0
  local ans="" rc nonce af req="$STATE/approval-request.json" id="${2:-}"
  printf '%s\nType "yes" to continue: ' "$1" >&2
  if [ -n "$id" ] && [ -n "${RUN_ID:-}" ]; then
    nonce="$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')"
    printf '{"run_id":"%s","id":"%s","nonce":"%s","at":"%s"}\n' "$RUN_ID" "$id" "$nonce" "$(date -u +%FT%TZ)" >"$req.part" && mv "$req.part" "$req"
    af="$STATE/approvals/$RUN_ID.$id"
    while :; do
      IFS= read -r -t 1 ans && break
      rc=$?
      if [ "$rc" -le 128 ]; then rm -f "$req"; die "no answer; aborting"; fi
      if [ -f "$af" ] && [ ! -L "$af" ] && [ -O "$af" ] && [ "$(cat "$af" 2>/dev/null)" = "approved $RUN_ID $id $nonce" ]; then
        rm -f "$af" "$req"; event approved "$id" "page"; printf 'approved from the page\n' >&2; log "approved from the page: $id"; return 0
      fi
    done
    rm -f "$req"
  else
    read -r ans || die "no answer; aborting"
  fi
  [ "$ans" = "yes" ] || die "aborted by user; nothing was changed by this phase"
  [ -z "$id" ] || event approved "$id" "terminal"
}

# Downtime is measured on this server's clock only: from just before the first old app is stopped
# (written once, so a resumed run keeps it) to the moment verification passes (also once).
now_ms() { date +%s%3N; }
downtime_start() {
  [ -s "$STATE/downtime-start" ] && return 0
  now_ms >"$STATE/downtime-start.part" && mv "$STATE/downtime-start.part" "$STATE/downtime-start"
  event mark downtime-start "$(cat "$STATE/downtime-start")"
}
downtime_end() {
  [ -s "$STATE/downtime-start" ] || return 0
  [ -s "$STATE/downtime-end" ] && return 0
  now_ms >"$STATE/downtime-end.part" && mv "$STATE/downtime-end.part" "$STATE/downtime-end"
  event mark downtime-end "$(cat "$STATE/downtime-end")"
}

# ---- SSH to the old server (temporary access, host key pinned) ---------------
setup_ssh() {
  local w="$STATE/ssh"
  {
    echo '#!/bin/sh'
    printf 'exec ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -o UserKnownHostsFile=%q -o ConnectTimeout=15 -o ServerAliveInterval=15 -p %q' "$STATE/known_hosts" "$OLD_PORT"
    if [ -n "$OLD_KEY" ]; then printf ' -o IdentitiesOnly=yes -i %q' "$OLD_KEY"; fi
    printf ' "$@"\n'
  } >"$w"
  chmod 700 "$w"
  # Fixed-target wrapper for the read-only watcher: it only ever reaches the old server.
  {
    echo '#!/bin/sh'
    printf 'exec %q %q -- "$@"\n' "$w" "$OLD_USER@$OLD_HOST"
  } >"$STATE/ssh-old"
  chmod 700 "$STATE/ssh-old"
}

pin_host_key() {
  local line fp ok=0 scan
  scan="$(ssh-keyscan -p "$OLD_PORT" -T 10 -t ed25519,ecdsa,rsa "$OLD_HOST" 2>/dev/null)" || true
  [ -n "$scan" ] || die "cannot read the SSH host key of $OLD_HOST:$OLD_PORT"
  : >"$STATE/known_hosts.new"
  while IFS= read -r line; do
    [ -n "$line" ] || continue
    fp="$(printf '%s\n' "$line" | ssh-keygen -lf - -E sha256 2>/dev/null | awk '{print $2}')"
    if [ "$fp" = "$OLD_FINGERPRINT" ]; then printf '%s\n' "$line" >>"$STATE/known_hosts.new"; ok=1; fi
  done <<<"$scan"
  [ "$ok" = 1 ] || { rm -f "$STATE/known_hosts.new"; die "the old server's host key does not match the fingerprint given to 'hopover generate' (possible interception). Not connecting."; }
  mv "$STATE/known_hosts.new" "$STATE/known_hosts"
}

# old CMD: run a shell command on the old server (as the SSH user).
old() { "$STATE/ssh" "$OLD_USER@$OLD_HOST" -- "$1"; }
# old_root CMD: as root (through sudo when the SSH user is not root).
old_root() {
  if [ "$OLD_SUDO" = 1 ]; then old "sudo -n sh -c '${1//\'/\'\\\'\'}'"; else old "$1"; fi
}

# old_is FLAG PATH: `test FLAG PATH` on the old server. The answer is spelled out, so a dropped
# connection or a refused sudo stops the step instead of being taken for "no, it is gone".
old_is() {
  local a
  a="$(old_root "if test $1 '${2//\'/\'\\\'\'}'; then echo yes; else echo no; fi")" || a=""
  case "$a" in *yes) return 0;; *no) return 1;; esac
  die "the old server did not answer while looking at $2. Run the same command again"
}

# note_existing PATH: something is already at a place Hopover will copy to. The final copy must not
# delete files there that never came from the old server. Runs before the first copy only.
note_existing() {
  [ -e "$1" ] || return 0
  if [ -d "$1" ] && [ -z "$(ls -A -- "$1" 2>/dev/null | head -n1)" ]; then return 0; fi
  warn "$1 already exists on this server: files with the same name are replaced by the old server's, other files are kept"
  printf '%s\n' "$1" >>"$STATE/pre-existing"
}

# copy_from_old PATH [EXCLUDE_ABS_PATH...]: pull a file or directory from the
# old server to the same absolute path here. Read-only on the old server.
# With FINAL=1 (after the old apps are stopped) files that vanished on the old
# side are removed HERE, never there. In a folder that existed here before the migration only stale
# SQLite side files are removed (applying one to a newer database would damage it).
copy_from_old() {
  local p="$1" x rel args=() isdir=0
  shift
  [ "$OLD_SUDO" = 1 ] && args+=(--rsync-path="sudo -n rsync")
  for x in "$@"; do
    case "$x" in "$p"/*) args+=(--exclude="/${x#"$p"/}");; esac
  done
  # A home folder: this server's own login keys stay, or you could be locked out.
  case "$p" in /home/*/*) ;; /home/*) args+=(--exclude=/.ssh);; esac
  if old_is -d "$p"; then isdir=1; fi
  log "  rsync $p"; event note "${CURRENT_STEP:-}" "copying $p"
  if [ "$isdir" = 1 ]; then
    mkdir -p -- "$p"
    if [ "${FINAL:-0}" = 1 ]; then
      args+=(--delete)
      if grep -qxF -- "$p" "$STATE/pre-existing" 2>/dev/null; then args+=('--filter=R *-wal' '--filter=R *-shm' '--filter=R *-journal' '--filter=P *'); fi
    fi
    rsync -s -aHAX --numeric-ids --partial --info=stats1,progress2 "${args[@]}" -e "$STATE/ssh" -- "$OLD_USER@$OLD_HOST:$p/" "$p/" >>"$STATE/logs/rsync.log" 2>&1 || rsync_rc $? "$p" || return $?
  else
    mkdir -p -- "$(dirname -- "$p")"
    rsync -s -aHAX --numeric-ids --partial --info=stats1,progress2 "${args[@]}" -e "$STATE/ssh" -- "$OLD_USER@$OLD_HOST:$p" "$p" >>"$STATE/logs/rsync.log" 2>&1 || rsync_rc $? "$p" || return $?
  fi
}

# copy_maybe PATH: like copy_from_old for files that may legitimately be gone
# (SQLite -wal/-shm/-journal after the app stopped). If it is gone on the old
# server, a stale copy here is removed: it must never be applied to a newer DB.
copy_maybe() {
  if old_is -e "$1"; then copy_from_old "$1"; else rm -f -- "$1"; fi
}

# rsync exit 24 means files vanished while copying: normal while apps run.
rsync_rc() {
  if [ "$1" = 24 ]; then warn "some files vanished while copying $2 (normal while the apps run)"; return 0; fi
  tr '\r' '\n' <"$STATE/logs/rsync.log" | tail -n 5 >&2
  return "$1"
}

copy_to_pending() {        # save a job definition under $STATE/jobs-pending (not installed)
  local args=()
  [ "$OLD_SUDO" = 1 ] && args+=(--rsync-path="sudo -n rsync")
  mkdir -p -- "$STATE/jobs-pending$(dirname -- "$1")"
  rsync -s -aHAX --numeric-ids "${args[@]}" -e "$STATE/ssh" -- "$OLD_USER@$OLD_HOST:$1" "$STATE/jobs-pending$1" >>"$STATE/logs/rsync.log" 2>&1 || warn "could not save $1"
}

ensure_image() {            # ensure_image DIGEST_REF TAG
  if ! docker image inspect "$1" >/dev/null 2>&1; then docker pull "$1" >>"$STATE/logs/docker.log" 2>&1; fi
  [ -z "${2:-}" ] || docker tag "$1" "$2"
}

ensure_local_image() {      # ensure_local_image IMAGE_ID TAG: exact image copied with docker save|load
  if ! docker image inspect "$1" >/dev/null 2>&1; then
    old_root "docker save $1" | docker load >>"$STATE/logs/docker.log"
  fi
  docker tag "$1" "$2"
}

ensure_network() {          # ensure_network NAME DRIVER IPV6 SUBNET...
  local n="$1" d="$2" v6="$3"; shift 3
  docker network inspect "$n" >/dev/null 2>&1 && return 0
  local args=(--driver "$d") s
  [ "$v6" = 1 ] && args+=(--ipv6)
  for s in "$@"; do args+=(--subnet "$s"); done
  docker network create "${args[@]}" "$n" >/dev/null
}

wait_ready() {              # wait_ready CONTAINER: healthy, or running for 5s if no healthcheck
  local c="$1" i st
  for i in $(seq 1 60); do
    st="$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}' "$c" 2>/dev/null || true)"
    case "$st" in healthy) return 0;; running) [ "$i" -ge 3 ] && return 0;; esac
    sleep 2
  done
  warn "$c is not healthy yet (state: ${st:-unknown})"; return 1
}

pg_wait() {                 # pg_wait CONTAINER
  # Over TCP: while the image sets up a new data folder it runs a temporary server that listens only
  # on the socket, and restarts it. A restore started then would be cut off. Fall back to the socket
  # after 30 s for a server that is configured without TCP.
  local i
  for i in $(seq 1 60); do
    docker exec "$1" sh -c 'pg_isready -q -h 127.0.0.1 -U "${POSTGRES_USER:-postgres}"' >/dev/null 2>&1 && return 0
    [ "$i" -gt 15 ] && docker exec "$1" sh -c 'pg_isready -q -U "${POSTGRES_USER:-postgres}"' >/dev/null 2>&1 && return 0
    sleep 2
  done
  die "PostgreSQL in $1 did not become ready"
}

# restart_old: start what the cutover stopped, last stopped first. Sets bad=1 (rollback_old's own
# variable) when a container that is still there could not be started.
restart_old() {
  local c rc
  [ -f "$STATE/stopped-containers" ] || return 0
  while IFS= read -r c; do
    rc=0
    old_root "n=\$(docker ps -a --format '{{.Names}}') || exit 1; printf '%s\\n' \"\$n\" | grep -qxF '$c' || exit 3; docker start '$c' >/dev/null" </dev/null || rc=$?
    case "$rc" in
      0) ;;
      3) warn "$c is no longer on the old server, so it was not started";;
      *) warn "could not start $c on the old server"; bad=1;;
    esac
  done < <(tac "$STATE/stopped-containers" | awk '!seen[$0]++')
}

status_cmd() {
  local f
  echo "Finished steps in $STATE/done:"
  for f in "$STATE"/done/*; do [ -e "$f" ] && printf '  %s  %s\n' "$(cat "$f")" "$(basename "$f")"; done
  return 0
}

reset_step() { [ -n "${1:-}" ] || die "usage: reset-step STEP-ID"; rm -f "$STATE/done/$1"; log "step $1 will run again"; }

require_root() { [ "$(id -u)" = 0 ] || die "run as root on the NEW server (sudo)"; }
