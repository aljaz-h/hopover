#!/usr/bin/env bash
# Rehearsal helper (run on NEW by finish-on-windows.ps1): opens pairing in the background and
# prints "CODE <code>" and "FINGERPRINT <fingerprint>". It stops any pairing left from before.
set -u
cd "$HOME" || exit 1
pkill -INT -f '[h]opover pair' 2>/dev/null; sleep 1
rm -f received-report.json pair.out
setsid nohup ./hopover pair start --report "$HOME/received-report.json" >pair.out 2>&1 </dev/null &
for _ in $(seq 1 40); do grep -q 'HOP1-' pair.out 2>/dev/null && break; sleep 0.5; done
code="$(grep -o 'HOP1-[A-Z0-9-]*' pair.out | head -n1)"
fp="$(grep -A1 'certificate fingerprint' pair.out | tail -n1 | sed 's/^ *//')"
[ -n "$code" ] || { echo "FAILED to open pairing:"; cat pair.out; exit 1; }
echo "CODE $code"
echo "FINGERPRINT $fp"
