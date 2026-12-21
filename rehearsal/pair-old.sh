#!/usr/bin/env bash
# Rehearsal helper (run on OLD by finish-on-windows.ps1):
#   pair-old.sh join HOST:PORT   pairs with the code in ~/code.txt, then tries the same code again
#   pair-old.sh sha              prints the hash of ~/report.json
#   pair-old.sh portcheck HOST PORT
set -u
cd "$HOME" || exit 1
SUDO=""; [ "$(id -u)" = 0 ] || SUDO="sudo"
case "${1:-}" in
  join)
    addr="${2:?HOST:PORT}"
    [ -f report.json ] || { echo "no report.json here: run the scan first"; exit 1; }
    $SUDO pkill -INT -f '[h]opover (scan --pair-to|pair join)' 2>/dev/null; sleep 1
    echo "== first join (pairs, hands over the report, keeps reporting until the timeout)"
    $SUDO timeout 8 ./hopover pair join --to "$addr" --report report.json --code-file code.txt 2>&1 | sed 's/^/  /'
    first="${PIPESTATUS[0]}"
    echo "== second join with the same code (must be refused)"
    $SUDO timeout 8 ./hopover pair join --to "$addr" --report report.json --code-file code.txt 2>&1 | sed 's/^/  /'
    second="${PIPESTATUS[0]}"
    echo "RESULT first=$first second=$second" ;;
  sha) sha256sum report.json | cut -d' ' -f1 ;;
  portcheck)
    if timeout 3 bash -c "</dev/tcp/${2:?host}/${3:?port}" 2>/dev/null; then echo "PORT open"; else echo "PORT closed"; fi ;;
  *) echo "usage: pair-old.sh join HOST:PORT | sha | portcheck HOST PORT"; exit 2 ;;
esac
