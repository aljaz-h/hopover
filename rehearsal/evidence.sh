#!/usr/bin/env bash
# Collects what is useful for diagnosing a rehearsal run, and refuses to print anything if a
# canary secret from the seed shows up in it. Run it on the NEW server after the run (or on
# the OLD server for its side) and send the output:
#
#   sudo ./evidence.sh rehearsal-canaries.txt > evidence-new.txt
#
# Included: OS and versions, the step list, events.log, the migration log (it holds no secret
# values), container states, listening ports. NOT included: the state directory's logs/ and
# dumps/ (they can hold data fragments) and any file of the apps.
set -uo pipefail
CANARIES="${1:?usage: evidence.sh rehearsal-canaries.txt}"
STATE="${HOPOVER_STATE:-/var/lib/hopover}"
OUT="$(mktemp)"; trap 'rm -f "$OUT"' EXIT
{
  echo "== collected $(date -u +%FT%TZ) on $(hostname)"
  echo "== os";      grep -E '^(PRETTY_NAME|VERSION_ID)=' /etc/os-release 2>/dev/null; uname -m
  echo "== docker";  docker version --format 'server {{.Server.Version}} client {{.Client.Version}}' 2>&1 | head -n 2
  echo "== hopover"; ./hopover version 2>&1 | head -n 1
  echo "== steps (from steps.tsv, then done/)"; cat "$STATE/steps.tsv" 2>/dev/null
  for f in "$STATE"/done/*; do [ -e "$f" ] && printf 'done  %s  %s\n' "$(cat "$f")" "$(basename "$f")"; done
  echo "== events.log"; cat "$STATE/events.log" 2>/dev/null
  echo "== migration log (last 200 lines)"; tail -n 200 "${HOPOVER_LOG:-/var/log/hopover-migrate.log}" 2>/dev/null
  echo "== containers"; docker ps -a --format '{{.Names}}  {{.Status}}' 2>&1
  echo "== listening ports"; ss -H -ltn 2>/dev/null | awk '{print $4}' | sort -u
} >"$OUT" 2>&1
while IFS= read -r s; do
  [ -n "$s" ] || continue
  if grep -qF -- "$s" "$OUT"; then
    echo "REFUSED: a canary secret appears in the evidence, so nothing was printed. That is a finding: tell me which section ('grep -nF' the canary in $STATE/events.log and the log)." >&2
    exit 1
  fi
done <"$CANARIES"
cat "$OUT"
