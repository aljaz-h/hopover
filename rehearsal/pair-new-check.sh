#!/usr/bin/env bash
# Rehearsal helper (run on NEW): reports the received report's mode and hash, then closes pairing.
set -u
cd "$HOME" || exit 1
f=received-report.json
if [ -f "$f" ]; then echo "MODE $(stat -c %a "$f")"; echo "SHA $(sha256sum "$f" | cut -d' ' -f1)"; else echo "MISSING"; fi
pkill -INT -f '[h]opover pair start' 2>/dev/null
for _ in $(seq 1 30); do pgrep -f '[h]opover pair start' >/dev/null || break; sleep 0.5; done
if pgrep -f '[h]opover pair start' >/dev/null; then echo "STILL_RUNNING"; else echo "STOPPED"; fi
echo "== what pair start printed last"; tail -n 6 pair.out 2>/dev/null
