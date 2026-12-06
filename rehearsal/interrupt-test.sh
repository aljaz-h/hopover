#!/usr/bin/env bash
# Interrupts a phase of migrate.sh in the middle of one step, checks what that leaves
# behind, then resumes with the same command and checks it finishes. Run it on the NEW
# rehearsal server. It runs YOUR migrate.sh, so it touches the old server exactly as that
# phase does: use it only in the rehearsal.
#
#   sudo ./interrupt-test.sh --this-is-a-rehearsal ./migrate.sh PHASE STEP-ID [INT|TERM|KILL] [SECONDS]
#
#   PHASE     copy | cutover | start
#   STEP-ID   a step that PHASE runs, e.g. copy-first, cut-final-sync, or start-restore-pg1 (which
#             `cutover` reaches after the final sync)
#             (see steps.tsv in the state directory, or `./migrate.sh status`)
#   SIGNAL    INT (like Ctrl-C, default), TERM, or KILL (no chance to clean up)
#   SECONDS   wait this long after the step starts before signalling (default 2)
#
# The signal goes to the whole process group, so rsync and ssh stop too, as with a real
# Ctrl-C or a dropped terminal.
set -uo pipefail
STATE="${HOPOVER_STATE:-/var/lib/hopover}"
fail=0
ok()  { echo "PASS  $*"; }
bad() { echo "FAIL  $*"; fail=1; }
die() { echo "ERROR: $*" >&2; exit 2; }

[ "${1:-}" = "--this-is-a-rehearsal" ] || die "this interrupts a migration step on purpose. Run it only in the rehearsal, with --this-is-a-rehearsal as the first argument"
shift
SCRIPT="${1:?usage: interrupt-test.sh --this-is-a-rehearsal ./migrate.sh PHASE STEP-ID [INT|TERM|KILL] [SECONDS]}"
PHASE="${2:?phase}"; STEP="${3:?step id}"; SIG="${4:-INT}"; DELAY="${5:-2}"
[ -f "$SCRIPT" ] || die "$SCRIPT not found"
case "$PHASE" in copy|cutover|start) ;; *) die "phase must be copy, cutover or start" ;; esac
[[ "$STEP" =~ ^[a-z0-9-]+$ ]] || die "bad step id"
case "$SIG" in INT|TERM|KILL) ;; *) die "signal must be INT, TERM or KILL" ;; esac
[[ "$DELAY" =~ ^[0-9]+$ ]] || die "SECONDS must be a whole number"
# Rehearsal servers run as root; a test may point HOPOVER_STATE at a temporary directory instead.
[ "$(id -u)" = 0 ] || [ -n "${HOPOVER_STATE:-}" ] || die "run as root (sudo)"
[ -d "$STATE" ] || die "no state directory $STATE: run the earlier phases first"
# The step may belong to a later phase that PHASE runs through (cutover continues into start and verify).
grep -q "^$STEP	" "$STATE/steps.tsv" 2>/dev/null || die "'$STEP' is not a step of this migration (see $STATE/steps.tsv)"
[ ! -e "$STATE/done/$STEP" ] || die "step '$STEP' is already done; there is nothing to interrupt. For a cutover step run rollback-old first, or use ./migrate.sh reset-step $STEP"

OUT="$(mktemp)"; trap 'rm -f "$OUT"' EXIT
before="$(wc -l <"$STATE/events.log" 2>/dev/null || echo 0)"
echo "== running: $SCRIPT $PHASE --yes   (will send SIG$SIG ${DELAY}s after step '$STEP' starts)"
# A shell starts background jobs with SIGINT ignored, which would make Ctrl-C a no-op here.
# perl (in every Debian and Ubuntu base install) opens a new session, restores the default
# signal handling and then becomes the script, so the signal behaves as at a real terminal.
command -v perl >/dev/null 2>&1 || die "perl is needed to start the run with normal signal handling (apt-get install perl-base)"
perl -MPOSIX -e 'POSIX::setsid(); $SIG{INT} = q(DEFAULT); $SIG{QUIT} = q(DEFAULT); $SIG{HUP} = q(DEFAULT); exec @ARGV or die "exec: $!"' \
  bash "$SCRIPT" "$PHASE" --yes >"$OUT" 2>&1 </dev/null &
pid=$!

# Wait for the step to start (a line "start<TAB>STEP" that was not there before).
started=0
for _ in $(seq 1 1200); do
  if tail -n +"$((before + 1))" "$STATE/events.log" 2>/dev/null | awk -F'\t' -v s="$STEP" '$2=="start" && $3==s {f=1} END{exit !f}'; then started=1; break; fi
  kill -0 "$pid" 2>/dev/null || break
  sleep 0.5
done
if [ "$started" != 1 ]; then
  kill -KILL -- "-$pid" 2>/dev/null
  echo "---- output ----"; cat "$OUT"
  die "step '$STEP' never started (the script stopped earlier, see above)"
fi
sleep "$DELAY"
kill -0 "$pid" 2>/dev/null || { echo "---- output ----"; cat "$OUT"; die "the step finished before it could be interrupted: use a larger file or a smaller SECONDS"; }
echo "== sending SIG$SIG to the process group of the running migration"
kill -"$SIG" -- "-$pid"
for _ in $(seq 1 60); do kill -0 "$pid" 2>/dev/null || break; sleep 0.5; done
if kill -0 "$pid" 2>/dev/null; then kill -KILL -- "-$pid" 2>/dev/null; bad "the script did not stop within 30 s of SIG$SIG"; fi
wait "$pid" 2>/dev/null; rc=$?
echo "== the interrupted run exited with status $rc"
echo "---- its last lines ----"; tail -n 6 "$OUT"; echo "------------------------"

[ "$rc" != 0 ] && ok "the interrupted run did not report success (exit $rc)" || bad "the interrupted run exited 0"
[ ! -e "$STATE/done/$STEP" ] && ok "step '$STEP' is NOT recorded as done" || bad "step '$STEP' was recorded as done although it was interrupted"
if [ "$SIG" = KILL ]; then
  [ -f "$STATE/run.pid" ] && ! kill -0 "$(cat "$STATE/run.pid")" 2>/dev/null && ok "a stale run.pid was left (expected after KILL) and no process holds it"
else
  grep -q "INTERRUPTED at step '$STEP'" "$OUT" && ok "the script said which step was interrupted" || bad "no INTERRUPTED message for '$STEP'"
  awk -F'\t' -v s="$STEP" '$2=="fail" && $3==s {f=1} END{exit !f}' "$STATE/events.log" && ok "the interruption is in events.log (the watch page shows it as failed)" || bad "events.log has no failure for '$STEP'"
  [ ! -e "$STATE/run.pid" ] && ok "run.pid was cleaned up" || bad "run.pid left behind after SIG$SIG"
fi
pgrep -f "rsync.*$STEP" >/dev/null 2>&1 && bad "an rsync of the interrupted run is still running"
# steps that this phase will list again (from its first step on) and that are already done
donebefore=0
while IFS=$'\t' read -r sid sphase _; do
  [ "$sphase" = "$PHASE" ] && seen=1
  [ "${seen:-0}" = 1 ] && [ -e "$STATE/done/$sid" ] && donebefore=$((donebefore + 1))
done <"$STATE/steps.tsv"

echo "== resuming: $SCRIPT $PHASE --yes"
bash "$SCRIPT" "$PHASE" --yes >"$OUT" 2>&1 </dev/null
rc=$?
tail -n 8 "$OUT"
[ "$rc" = 0 ] && ok "the same command finished the phase (exit 0)" || bad "resume failed with exit $rc (output above)"
[ -e "$STATE/done/$STEP" ] && ok "step '$STEP' is now done" || bad "step '$STEP' is still not done"
skips="$(grep -c '^[0-9:]* skip ' "$OUT" || true)"
[ "$skips" -ge "$donebefore" ] 2>/dev/null && ok "steps that were already done were skipped ($skips skipped)" || bad "expected at least $donebefore skipped steps, saw $skips"
[ ! -e "$STATE/run.pid" ] && ok "run.pid cleaned up after the resumed run" || bad "run.pid left behind"
echo
[ "$fail" = 0 ] && echo "interrupt test: ALL PASS" || echo "interrupt test: FAILED (see FAIL lines)"
exit $fail
