#!/usr/bin/env bash
# End-to-end rehearsal with a headless browser: scan and select on OLD, generate, prepare and copy on
# NEW, then drive the pages (selection, review, pairing, cutover with both approvals) and check the data
# afterwards. Run it on the NEW rehearsal server, as root, from the folder that holds ./hopover and
# ./rehearsal (normally /home/ubuntu):
#
#   sudo OLD_IP=10.97.0.88 bash rehearsal/e2e/e2e.sh --i-am-on-a-throwaway-server
#
# It starts from a clean slate: it rolls NEW's previous migration back (OLD's apps are started again),
# removes NEW's migration state, plants a small file that mentions OLD's address (for the review page),
# and runs everything again. Only for the throwaway rehearsal servers.
#
# Needs: the rehearsal seed on OLD (seed-old.sh), SSH from NEW to OLD with /root/hopover_key (the Windows
# wrapper sets that up), rehearsal-expected.env and rehearsal-canaries.txt in this folder.
set -uo pipefail
[ "${1:-}" = "--i-am-on-a-throwaway-server" ] || { echo "Run it only on the throwaway rehearsal servers: $0 --i-am-on-a-throwaway-server" >&2; exit 2; }
[ "$(id -u)" = 0 ] || { echo "run as root (sudo)" >&2; exit 2; }
OLD_IP="${OLD_IP:?set OLD_IP to the address of the old server}"
OLD_USER="${OLD_USER:-ubuntu}"
OLD_SUDO="${OLD_SUDO-sudo}"                 # "" when the old user is root
KEY="${KEY:-/root/hopover_key}"
WORK="${WORK:-$PWD}"                        # holds ./hopover, ./rehearsal, migrate.sh ...
if [ "$OLD_USER" = root ]; then OLD_DIR="${OLD_DIR:-/root}"; else OLD_DIR="${OLD_DIR:-/home/$OLD_USER}"; fi
APP=/srv/rehearsal/app
E2E=/root/e2e
OUT="$WORK/e2e-shots"
mkdir -p "$E2E" "$OUT"
# NEW's own address: given by the caller, else the one used to reach OLD, else the first one it has.
NEW_IP="${NEW_IP:-}"
if [ -z "$NEW_IP" ]; then NEW_IP="$(ip -4 route get "$OLD_IP" 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="src") print $(i+1)}' | head -n1)" || NEW_IP=""; fi
if [ -z "${NEW_IP:-}" ]; then NEW_IP="$(hostname -I 2>/dev/null | awk '{print $1}')" || NEW_IP=""; fi
[ -n "${NEW_IP:-}" ] || { echo "cannot work out NEW's own address (pass NEW_IP=... in the environment)" >&2; exit 2; }
SSHO=(-i "$KEY" -o BatchMode=yes -o StrictHostKeyChecking=accept-new -o ConnectTimeout=10)
old() { ssh "${SSHO[@]}" "$OLD_USER@$OLD_IP" "$@"; }
pass=0; fail=0
step() { printf '\n== %s\n' "$*"; }
ok()   { echo "PASS  $*"; pass=$((pass+1)); }
bad()  { echo "FAIL  $*"; fail=$((fail+1)); }
cd "$WORK" || exit 2

step "0. Preflight"
old true 2>/dev/null && ok "NEW can ssh to OLD ($OLD_USER@$OLD_IP) with $KEY" || { bad "NEW cannot ssh to OLD with $KEY (add $KEY.pub to ~/.ssh/authorized_keys of $OLD_USER on OLD)"; exit 1; }
[ -x ./hopover ] && [ -d ./rehearsal ] || { bad "run this from the folder with ./hopover and ./rehearsal"; exit 1; }
[ -f rehearsal-expected.env ] && [ -f rehearsal-canaries.txt ] || { bad "rehearsal-expected.env and rehearsal-canaries.txt are missing here (copy them from OLD's /root)"; exit 1; }
old "test -x $OLD_DIR/hopover && test -d $OLD_DIR/rehearsal" && ok "OLD has hopover and the rehearsal kit in $OLD_DIR" || { bad "copy hopover and rehearsal/ to OLD's $OLD_DIR"; exit 1; }
# Playwright needs Node.js 20 or newer; Ubuntu 24.04's own package is version 18. Take a current Node from
# nodejs.org when the installed one is missing or too old (checked against the published SHA-256).
nodemajor() { node --version 2>/dev/null | sed 's/^v\([0-9]*\).*/\1/'; }
nm="$(nodemajor)"; nm="${nm:-0}"
nodeupgraded=0
if [ "$nm" -lt 20 ]; then
  echo "      installing Node.js 22 from nodejs.org (the installed one is version $nm)"
  apt-get update -qq >/dev/null 2>&1; apt-get install -y -qq curl xz-utils ca-certificates >/dev/null 2>&1
  nbase=https://nodejs.org/dist/latest-v22.x
  if curl -fsSL "$nbase/SHASUMS256.txt" -o /tmp/node-sums.txt; then
    nfile="$(grep 'linux-x64.tar.xz' /tmp/node-sums.txt | awk '{print $2}' | head -n1)"
    if [ -n "$nfile" ] && curl -fsSL "$nbase/$nfile" -o "/tmp/$nfile" \
       && (cd /tmp && grep " $nfile\$" node-sums.txt | sha256sum -c - >/dev/null 2>&1); then
      mkdir -p /opt/node22 && tar -xJf "/tmp/$nfile" -C /opt/node22 --strip-components=1 \
        && ln -sf /opt/node22/bin/node /usr/local/bin/node && ln -sf /opt/node22/bin/npm /usr/local/bin/npm && ln -sf /opt/node22/bin/npx /usr/local/bin/npx
      hash -r; nodeupgraded=1
    fi
  fi
fi
nm="$(nodemajor)"; nm="${nm:-0}"
[ "$nm" -ge 20 ] && ok "node $(node --version)" || { bad "Node.js 20 or newer is needed and could not be installed (is nodejs.org reachable from this VM?)"; exit 1; }
if [ ! -d "$E2E/pw/node_modules/playwright" ] || [ "$nodeupgraded" = 1 ]; then
  mkdir -p "$E2E/pw" && (cd "$E2E/pw" && { [ -f package.json ] || npm init -y >/dev/null 2>&1; } && npm install playwright >"$E2E/npm.log" 2>&1 && npx playwright install --with-deps chromium >>"$E2E/npm.log" 2>&1)
fi
# The only real proof: start a browser and close it again.
if NODE_PATH="$E2E/pw/node_modules" node -e "const {chromium}=require('playwright');chromium.launch().then(b=>b.close()).then(()=>console.log('launched'))" 2>"$E2E/browser-check.txt" | grep -q launched; then
  ok "a headless Chromium starts"
else
  bad "Playwright or its Chromium does not start (see $E2E/npm.log and $E2E/browser-check.txt)"; head -n 5 "$E2E/browser-check.txt"; exit 1
fi
cp "$WORK/rehearsal/e2e/gui.js" "$E2E/gui.js"

step "1. Clean slate"
if [ -f ./migrate.sh ] && [ -d /var/lib/hopover/done ]; then echo yes | ./migrate.sh rollback-old >/dev/null 2>&1; fi
pkill -f '[h]opover watch' 2>/dev/null; pkill -f '[s]sh .*-L 8484' 2>/dev/null; true
old "$OLD_SUDO pkill -f '[h]opover sel' ; $OLD_SUDO pkill -f '[h]opover pair' ; true" >/dev/null 2>&1
rm -rf /var/lib/hopover migrate.sh hopover-changes.json hopover-changes.json.applied.json; rm -f /root/e2e/watch.log
old "cd $APP && $OLD_SUDO docker compose up -d >/dev/null 2>&1; cd /srv/rehearsal/proxy && $OLD_SUDO docker compose up -d >/dev/null 2>&1; $OLD_SUDO docker start legacy-redis >/dev/null 2>&1; true"
n="$(old "$OLD_SUDO docker ps --format '{{.Names}}' | grep -c rehearsal")"
[ "${n:-0}" -ge 4 ] && ok "OLD's four rehearsal containers are running" || bad "OLD's apps are not all running ($n of 4)"
printf 'site:\n  public_url: http://%s:8081\n  health: http://%s:8081/\n  name: rehearsal\n' "$OLD_IP" "$OLD_IP" | old "$OLD_SUDO tee $APP/extra.yml >/dev/null"
old "grep -q $OLD_IP $APP/extra.yml" && ok "planted extra.yml (mentions OLD's address) on OLD"

step "2. Scan and the selection page (on OLD, driven from here through an SSH tunnel)"
old "cd $OLD_DIR && $OLD_SUDO rm -f report.json && $OLD_SUDO ./hopover scan --out report.json >scan.log 2>&1; $OLD_SUDO chown $OLD_USER report.json scan.log; rm -f hopover-selection.json; (nohup setsid $OLD_SUDO ./hopover select --report report.json --out $OLD_DIR/hopover-selection.json > $OLD_DIR/e2e-select.log 2>&1 < /dev/null &); sleep 3"
rs="$(old "grep -c '\"state\": *\"running\"' $OLD_DIR/report.json")"
if [ "${rs:-0}" -ge 4 ]; then ok "the scan on OLD saw the running containers ($rs)"; else bad "the scan on OLD did not see the running containers (running entries: ${rs:-0}). scan.log:"; old "tail -n 20 $OLD_DIR/scan.log"; echo "E2E: FAILED"; exit 1; fi
ssh -f -N -o ExitOnForwardFailure=yes "${SSHO[@]}" -L 8484:127.0.0.1:8484 "$OLD_USER@$OLD_IP"
GUI_ENV=(E_OUT="$OUT" E_NEW_IP="$NEW_IP" E_OLD_IP="$OLD_IP" E_WATCH_LOG="$E2E/watch.log" E_SELECT_LOG="$OLD_DIR/e2e-select.log"
  E_WORK="$WORK" E_OLD_DIR="$OLD_DIR" E_OLD_SUDO="$OLD_SUDO" E_APP="$APP" NODE_PATH="$E2E/pw/node_modules"
  E_NEW_SH='["bash","-c"]'
  E_OLD_SH="[\"ssh\",\"-i\",\"$KEY\",\"-o\",\"BatchMode=yes\",\"-o\",\"StrictHostKeyChecking=accept-new\",\"$OLD_USER@$OLD_IP\"]")
gui() { env "${GUI_ENV[@]}" node "$E2E/gui.js" "$1" 2>&1 | tee -a "$E2E/gui-$1.txt"; return "${PIPESTATUS[0]}"; }
rm -f "$E2E"/gui-*.txt
gui selection; [ $? = 0 ] && ok "selection page stage" || bad "selection page stage"
pkill -f '[s]sh .*-L 8484' 2>/dev/null; true
old "$OLD_SUDO chown $OLD_USER $OLD_DIR/hopover-selection.json $OLD_DIR/report.json $OLD_DIR/e2e-select.log 2>/dev/null; true"
old "test -s $OLD_DIR/hopover-selection.json" && ok "the page saved hopover-selection.json on OLD" || bad "no hopover-selection.json on OLD"

step "3. Generate the script (on OLD) and bring it to NEW"
FP="$(old "ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub" | grep -o 'SHA256:[A-Za-z0-9+/]*' | head -n1)"
SUDOFLAG=""; [ -z "$OLD_SUDO" ] || SUDOFLAG="--old-sudo"
old "rm -f $OLD_DIR/migrate.sh"; old "cd $OLD_DIR && ./hopover generate --report $OLD_DIR/report.json --selection $OLD_DIR/hopover-selection.json --old-host $OLD_IP --old-user $OLD_USER $SUDOFLAG --ssh-key $KEY --old-host-fingerprint $FP --out migrate.sh >/dev/null" && ok "generated migrate.sh on OLD" || bad "generate failed"
for f in migrate.sh report.json hopover-selection.json; do scp "${SSHO[@]}" -q "$OLD_USER@$OLD_IP:$OLD_DIR/$f" "$WORK/$f" || bad "could not copy $f from OLD"; done
chmod +x migrate.sh 2>/dev/null; bash -n migrate.sh 2>/dev/null && ok "migrate.sh is on NEW and parses" || bad "migrate.sh is missing or does not parse"
if [ ! -s migrate.sh ] || [ ! -s hopover-selection.json ]; then
  echo; echo "Stopping: without the saved selection and the generated script nothing after this can run. Fix the FAIL lines above and run it again."
  echo "E2E: FAILED"; exit 1
fi

step "4. The migration page on NEW, then prepare and the first copy"
mkdir -p "$E2E"
./migrate.sh prepare --yes >"$E2E/prepare.log" 2>&1 && ok "prepare finished" || bad "prepare failed (see $E2E/prepare.log)"
# hopover watch needs the state folder that migrate.sh creates, so it starts after prepare.
(nohup setsid ./hopover watch --pair --pair-addr :8686 --report "$WORK/report.json" --selection "$WORK/hopover-selection.json" --old-ip "$OLD_IP" --new-ipv4 "$NEW_IP" --plan "$WORK/hopover-changes.json" >"$E2E/watch.log" 2>&1 </dev/null &)
for _ in $(seq 1 20); do grep -q 'http://127.0.0.1:8585/' "$E2E/watch.log" 2>/dev/null && break; sleep 0.5; done
if grep -q 'http://127.0.0.1:8585/' "$E2E/watch.log" 2>/dev/null; then ok "the migration page is running on NEW"; else bad "the migration page did not start:"; cat "$E2E/watch.log"; fi
./migrate.sh copy --yes >"$E2E/copy.log" 2>&1 && ok "the first copy finished" || bad "the first copy failed (see $E2E/copy.log)"
old "cd $OLD_DIR && $OLD_SUDO env REHEARSAL_LATE_MB=60 ./rehearsal/snapshot-old.sh > snapshot.env" && scp "${SSHO[@]}" -q "$OLD_USER@$OLD_IP:$OLD_DIR/snapshot.env" "$WORK/snapshot.env" && ok "snapshot taken on OLD (a late file the first copy did not see)" || bad "snapshot failed"

step "5. The pages on NEW"
# the review can only be applied after the cutover's final copy (the page refuses before that), so it runs last
for st in progress pairing cutover review; do
  gui $st; [ $? = 0 ] && ok "$st stage" || bad "$st stage"
done

step "6. Data checks after the browser-driven cutover (the same checks as the manual run)"
old "cd $OLD_DIR && $OLD_SUDO ./rehearsal/check-old.sh > old-counts.env 2>/dev/null; true"
scp "${SSHO[@]}" -q "$OLD_USER@$OLD_IP:$OLD_DIR/old-counts.env" "$WORK/old-counts.env"
./rehearsal/check-new.sh rehearsal-expected.env old-counts.env snapshot.env rehearsal-canaries.txt report.json hopover-selection.json migrate.sh >"$E2E/check-new.txt" 2>&1
grep -c '^PASS' "$E2E/check-new.txt" | sed 's/^/      PASS lines in check-new: /'
if grep -q '^FAIL' "$E2E/check-new.txt"; then grep '^FAIL' "$E2E/check-new.txt"; bad "check-new.sh has FAIL lines"; else ok "check-new.sh: every line PASS"; fi

step "Diagnostics (saved next to the screenshots)"
{ echo "== hopover version / sha256"; ./hopover version; sha256sum ./hopover
  echo "== steps.tsv"; cat /var/lib/hopover/steps.tsv
  echo "== events.log"; cat /var/lib/hopover/events.log
  echo "== cutover.out"; cat "$WORK/cutover.out"
  echo "== docker ps -a"; docker ps -a 2>&1
  echo "== dumps"; ls -la /var/lib/hopover/dumps 2>&1; } > "$E2E/diagnostics.txt" 2>&1
cp -f "$E2E/diagnostics.txt" "$OUT/diagnostics.txt" 2>/dev/null
echo "      hopover binary: $(sha256sum ./hopover | cut -c1-16)... (expected 4161892c052c5654 for the latest build)"

step "Summary"
pkill -f '[h]opover watch' 2>/dev/null
cat "$E2E"/gui-*.txt "$E2E/check-new.txt" > "$OUT/all-results.txt" 2>/dev/null
guif="$(cat "$E2E"/gui-*.txt | grep -c '^FAIL')"; guip="$(cat "$E2E"/gui-*.txt | grep -c '^PASS')"
echo "browser checks: $guip PASS, $guif FAIL.   steps: $pass ok, $fail failed."
echo "Screenshots and results: $OUT"
chown -R "$(stat -c %U "$WORK")" "$OUT" 2>/dev/null
[ "$fail" = 0 ] && [ "$guif" = 0 ] && { echo "E2E: ALL PASS"; exit 0; } || { echo "E2E: FAILED (see the FAIL lines above)"; exit 1; }
