# Hopover rehearsal: two disposable servers

**Goal:** prove the whole flow on two throwaway VPSs before you trust it with a real one:
scan, select, generate, copy, cutover, verify, **an interrupted run that resumes**, **a
rollback**, a second cutover, and **a check that no data was lost, changed or doubled**.

Nothing here touches a real server. **Both machines are destroyed at the end.** Nothing in
this kit has been run on real servers yet: expect to find things. A failed step is a
finding, not a failure of the rehearsal; write down the exact message.

> **Already run once in a sandbox** (two servers on one machine, real Docker, systemd, ssh and rsync): see
> [LAB-RESULTS.md](LAB-RESULTS.md). It found and fixed four real bugs. Real Nginx Proxy Manager (step 11)
> could not be pulled there, so that step, and a run on genuinely separate machines, are still yours to do.

## What this proves, and what it cannot

| What | Proven by | Where |
|---|---|---|
| PostgreSQL (20 000 rows, no primary key, plus a live heartbeat) arrives exactly, never doubled | `check-new.sh`: exact count and sha256 of content | NEW |
| SQLite (20 000 rows plus a live WAL-mode heartbeat) arrives exactly and passes `integrity_check` | `check-new.sh` | NEW |
| A 300 MiB file and a 200 MiB file written after the first copy arrive intact | sha256 in `check-new.sh` | NEW |
| An interrupted copy resumes (Ctrl-C) | `interrupt-test.sh` step 5 | NEW |
| A **killed** cutover (no cleanup) resumes, and rollback still restores every job | `interrupt-test.sh` step 7 + `check-old.sh --after-rollback` | both |
| Rollback puts OLD back byte-for-byte and stops the copies on NEW | `check-old.sh --after-rollback`, `check-new.sh --after-rollback` | both |
| A second cutover after rollback restores the **new** dump into a clean database | `check-new.sh` after step 10 (exact count: nothing doubled) | NEW |
| An interrupted PostgreSQL restore resumes | `interrupt-test.sh` step 10 | NEW |
| Nothing on OLD was deleted | `check-old.sh` | OLD |
| No secret value in anything Hopover wrote | `check-new.sh`, `evidence.sh` | NEW |
| Nginx Proxy Manager API changes work against a real NPM | step 11 (by hand) | NEW |

The same logic is covered by automated tests with fake servers (`go test ./internal/migrate`),
including a real SIGINT and SIGKILL in the middle of a step. What only real servers can show:
real Docker, rsync over a real network, real PostgreSQL and NPM, real timing.

## You need

- Two fresh **Ubuntu or Debian x86-64** VPSs from one provider, about 2 vCPU / 2 GB RAM /
  25 GB disk each (the seed writes about 500 MiB of random data; NEW needs the same again).
  Call them **OLD** and **NEW**. NEW must be able to reach OLD on SSH (port 22).
  Expect one to two hours and a few cents of hosting.
- Your own computer, to carry a few small files between the two servers.
- This repository built on your computer: `go build -o hopover ./cmd/hopover`
  (Go 1.27 downloads itself).
- Nothing real on either server. Use a fresh project at the provider so a mistake cannot
  reach anything else.

## No money for VPSs? Use two free VMs on your own computer

Install [Multipass](https://multipass.run) (free; Windows, macOS on Intel, Linux). You need an
**x86-64** computer with about 8 GB RAM and 30 GB free disk. (Apple Silicon and other ARM computers
cannot do this: Hopover is x86-64 only. Use two hourly VPSs, which cost a few cents if you destroy
them straight after.) Then, on your computer, in the repository:

```bash
GOOS=linux GOARCH=amd64 go build -o hopover ./cmd/hopover
./rehearsal/local-vms.sh up        # two Ubuntu 24.04 VMs: hop-old and hop-new
./rehearsal/local-vms.sh push      # copies hopover and rehearsal/ into both
./rehearsal/local-vms.sh ips       # hop-old's address is OLD_IP, hop-new's is NEW_IP
./rehearsal/local-vms.sh shell old # a shell on OLD; open a second terminal for `shell new`
```

Then follow the steps below, with these differences:

- Use smaller data so it fits: seed with `sudo env REHEARSAL_BIG_MB=100 ./rehearsal/seed-old.sh --i-am-on-a-throwaway-server`
  and run the snapshot as `sudo env REHEARSAL_LATE_MB=60 ./rehearsal/snapshot-old.sh > snapshot.env`.
  If the interrupt helper says a step finished too fast, use `SECONDS=0`.
- A VM has no public IP, so the page shows `REPLACE_WITH_OLD_SERVER_IP` in the generate command:
  type hop-old's address from `ips`. The scan's "public address" warnings do not apply.
- The VMs do not allow root SSH login. In step 3 add NEW's `/root/hopover_key.pub` to
  `/home/ubuntu/.ssh/authorized_keys` **on OLD** (not root's), and add `--old-user ubuntu --old-sudo` to the
  `generate` command. The `ubuntu` user already has passwordless sudo, which `--old-sudo` needs.
- Copy the small files between the VMs through your computer with
  `multipass transfer hop-old:/root/rehearsal-expected.env .` (then `multipass transfer file hop-new:/home/ubuntu/`;
  root-owned files: copy them to `/home/ubuntu` first with `sudo cp` and `sudo chown ubuntu`).
- When finished: `./rehearsal/local-vms.sh down` deletes both VMs.

This is the same flow on real Linux with real Docker, rsync, PostgreSQL and Nginx Proxy Manager, so it
finds the same kinds of problems. It cannot show provider-specific behaviour or real internet latency.
`local-vms.sh` is itself untested (I have no Multipass here): if a command in it fails, send me the message.

## 0. Prepare

1. Create OLD and NEW. Note OLD's public IP (`OLD_IP`) and NEW's (`NEW_IP`).
2. Copy `hopover` and the `rehearsal/` folder to both:
   `scp -r hopover rehearsal root@OLD:` and the same to NEW.
3. On OLD, note the SSH host key fingerprint:
   `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` (the `SHA256:...` part). The page shows
   it for you later if Hopover runs on OLD.

## 1. Seed OLD (on OLD)

```bash
sudo ./rehearsal/seed-old.sh --i-am-on-a-throwaway-server        # REHEARSAL_BIG_MB=300 by default
```

It builds a Compose project (PostgreSQL 16, nginx, a locally built worker that writes to
PostgreSQL and SQLite every 3 s), Nginx Proxy Manager 2.11.3, a `docker run` Redis, and the
three kinds of job (a cron line, a **systemd timer**, an executable **cron.daily script**),
plus fake canary secrets and the fixed data sets. It finishes in a few minutes.

Copy `/root/rehearsal-expected.env` and `/root/rehearsal-canaries.txt` to your computer, then to
NEW (`/root/`). They hold only fake values.

Optional, recommended: tunnel to NPM (`ssh -L 8181:127.0.0.1:81 root@OLD`), open
`http://127.0.0.1:8181`, create the admin user and one proxy host `rehearsal.example.test`
forwarding to `OLD_IP:8081`. This is for step 11.

## 2. Scan and select (on OLD)

```bash
sudo ./hopover scan --verbose --out report.json
./hopover select --report report.json --out hopover-selection.json
```

`select` prints a **one-time link**. From your computer: `ssh -L 8484:127.0.0.1:8484 root@OLD`,
then open the link in your browser. (Link used up, or the page says the session ended? Press
Enter in the terminal for a new one.)

**Check on the page:**

- Projects `rehearsal` and `rehearsal-proxy`; PostgreSQL in `rehearsal-db-1`; the SQLite file; NPM 2.11.3.
- `legacy-redis` is listed under **Needs attention** and is off.
- Under **Jobs and backups**: the cron line, the systemd timer, the `cron.daily` script, and a high-confidence backup.
- The total is about 0.5 GiB and **does not** include the PostgreSQL data volume twice.
- Untick `rehearsal-db-1` while `rehearsal` is ticked: a **Must fix** appears and **Save selection** is blocked. Tick it again.
- Click **Scan again** once. Your ticks are kept and nothing is marked New.

Select everything except `legacy-redis` and click **Save selection**. The page shows the exact
`./hopover generate ...` command; keep that page open.

**Check:** `grep -c Canary report.json hopover-selection.json` prints `0` for both.

## 3. Generate (on OLD)

On NEW: `ssh-keygen -t ed25519 -f /root/hopover_key -N ''`, then add `/root/hopover_key.pub` to
`/root/.ssh/authorized_keys` **on OLD** (temporary; step 13 removes it).

Run the command the page showed (fill in any `REPLACE_...` it could not know):

```bash
./hopover generate --report report.json --selection hopover-selection.json \
  --old-host OLD_IP --ssh-key /root/hopover_key --old-host-fingerprint SHA256:... \
  --out migrate.sh
```

Read the MANUAL lines it prints. Copy `migrate.sh` to NEW (`/root/`). It names your hosts and
paths but holds no secrets.

## 4. Prepare (on NEW)

```bash
sudo ./migrate.sh prepare
```

**Expected:** every step ends `done`; OLD is untouched and its apps still run.

## 5. Interrupted first copy (on NEW) — Ctrl-C, then resume

Do **not** run `copy` yet. The helper runs it for you, sends Ctrl-C two seconds into the copy,
checks what that left behind, then runs the same command again:

```bash
sudo ./rehearsal/interrupt-test.sh --this-is-a-rehearsal ./migrate.sh copy copy-first INT 2
```

**Expected:** `interrupt test: ALL PASS`. In particular: `copy-first` is *not* recorded as done,
the script printed `INTERRUPTED at step 'copy-first'`, `events.log` shows it as failed, and the
resumed run finished and skipped what was done. If it says the step finished before it could be
interrupted, give it a bigger file (`REHEARSAL_BIG_MB=1000` at seed time) or `SECONDS=1`.

Also run `sudo ./migrate.sh copy` once more by hand: every step prints `skip`.

Optional live view while any later step runs: `sudo ./hopover watch` on NEW, tunnel
`ssh -L 8585:127.0.0.1:8585 root@NEW`.

## 6. Before cutover (on OLD)

```bash
sudo ./rehearsal/snapshot-old.sh > snapshot.env
```

It records the heartbeat counts and adds a 200 MiB file that the first copy did not see (so the
final sync has real work). Copy `snapshot.env` to NEW.

## 7. Cutover, killed in the middle, then resumed (on NEW)

The **final sync** happens while OLD's apps and database are already stopped, which is the
worst moment to lose a connection. The helper sends `KILL` (no chance to clean up) one second
in, then resumes with the same command:

```bash
sudo ./rehearsal/interrupt-test.sh --this-is-a-rehearsal ./migrate.sh cutover cut-final-sync KILL 1
```

**Expected:** `ALL PASS`: `cut-final-sync` not recorded as done, a stale `run.pid` left (normal
after KILL) and ignored by the resumed run, and the resumed cutover finishes through
`verification passed`.

## 8. Check both sides (after cutover)

On OLD: `sudo ./rehearsal/check-old.sh > old-counts.env`. Copy `old-counts.env` to NEW.

On NEW:

```bash
sudo ./rehearsal/check-new.sh rehearsal-expected.env old-counts.env snapshot.env \
  rehearsal-canaries.txt report.json hopover-selection.json migrate.sh
```

**Every line must be `PASS`.** In particular: nothing was removed on OLD; the cron line is only
commented out, the timer is disabled and the `cron.daily` script lost its execute bit (all
three reversible); PostgreSQL `items` has exactly 20 000 rows with identical content; SQLite
`items` the same; both heartbeat tables have every row that existed before cutover; the 300 MiB
and 200 MiB files match their sha256; the locally built image is the exact one; NPM is the
same version; port 81 is localhost only; no secret value appears in anything Hopover wrote.

## 9. Rollback (on NEW, then check both sides)

```bash
sudo ./migrate.sh rollback-old          # type yes
```

It stops the copies on NEW first, then restarts OLD's containers and restores the jobs.

On OLD: `sudo ./rehearsal/check-old.sh --after-rollback rehearsal-expected.env`
On NEW: `sudo ./rehearsal/check-new.sh --after-rollback rehearsal-expected.env`

**Expected:** all `PASS`. On OLD: the four containers run again, `/etc/cron.d/rehearsal-backup` is
**byte-identical** to the seeded file, the timer is enabled and active, the `cron.daily` script is
executable again, and the fixed data sets are unchanged. On NEW: the copies are stopped (never
two live copies), the data is kept, and the cutover and start steps are cleared so a second
cutover redoes them.

## 10. Cutover again, with an interrupted restore (on NEW)

OLD kept writing heartbeats while it was back, so there is new data to bring over. On OLD:
`sudo ./rehearsal/snapshot-old.sh > snapshot2.env` (copy to NEW). Then on NEW, interrupt the
PostgreSQL **restore** with Ctrl-C and resume:

```bash
sudo ./rehearsal/interrupt-test.sh --this-is-a-rehearsal ./migrate.sh cutover start-restore-pg1 INT 1
```

**Expected:** `ALL PASS`. The restore starts from a clean database each time, so the interrupted
attempt leaves nothing behind that the resumed one could double. (If the restore finishes before
the signal, try `SECONDS=0`, and say so in the results.)

Then repeat the checks of step 8, with the new files:

```bash
# on OLD
sudo ./rehearsal/check-old.sh > old-counts.env        # copy to NEW
# on NEW
sudo ./rehearsal/check-new.sh rehearsal-expected.env old-counts.env snapshot2.env \
  rehearsal-canaries.txt report.json hopover-selection.json migrate.sh
```

**Every line must be `PASS`.** The exact-count checks are the point: a restore into a database
that still held the first restore would show 40 000 rows instead of 20 000.

## 11. Config review (on NEW; skip if you did not create the NPM host)

Pretend NEW has a new IP and a new domain:

```bash
printf 'admin@example.test\nTHE_PASSWORD_YOU_CHOSE\n' > /root/npm-login; chmod 600 /root/npm-login
./hopover review plan --report report.json --selection hopover-selection.json \
  --new-ipv4 NEW_IP --npm-url http://127.0.0.1:81 --npm-credentials-file /root/npm-login
./hopover review apply --plan hopover-changes.json     # answer y/n for each change
./hopover review undo  --plan hopover-changes.json
```

**Expected:** the proxy host's forward target `OLD_IP` is proposed as `NEW_IP`; the `.env` lines
with secrets are MANUAL. Open NPM and confirm the change really happened. This is the one place
Hopover talks to a real Nginx Proxy Manager API: report any field or HTTP error verbatim. Then
`undo` and confirm it is back.

## 12. Enable jobs (on NEW)

```bash
sudo ./migrate.sh enable-jobs
sudo /usr/local/bin/rehearsal-backup.sh && ls -l /srv/backups
sudo ./rehearsal/check-new.sh rehearsal-expected.env old-counts.env snapshot2.env rehearsal-canaries.txt ...   # the cron line now reports as installed
```

## 13. Collect evidence, remove access, destroy

```bash
sudo ./rehearsal/evidence.sh rehearsal-canaries.txt > evidence-new.txt     # on NEW
sudo ./rehearsal/evidence.sh rehearsal-canaries.txt > evidence-old.txt     # on OLD
```

It refuses to print anything if a canary secret appears in it (which would itself be a finding).
It leaves out the state directory's `logs/` and `dumps/`, which can hold data fragments.

Then delete the temporary key from OLD's `/root/.ssh/authorized_keys` and `/root/hopover_key*`
on NEW, and **destroy both VPSs** at the provider.

## Results

| Step | Pass? | Notes (exact message, time it took) |
|---|---|---|
| 2 scan: flags legacy-redis; no Canary in report; blocked save works; Scan again keeps ticks | | |
| 4 prepare | | |
| 5 interrupted copy (Ctrl-C) resumes | | |
| 7 cutover killed at `cut-final-sync` resumes | | |
| 8 check-old / check-new all PASS | | |
| 9 rollback: check-old and check-new `--after-rollback` PASS | | |
| 10 second cutover with interrupted restore resumes; exact counts PASS (nothing doubled) | | |
| 11 review plan/apply/undo against real NPM | | |
| 12 enable-jobs; backup runs | | |
| Evidence collected, nothing refused | | |

Send me `evidence-new.txt`, `evidence-old.txt` and the output of every check that had a `FAIL`
line. `/var/lib/hopover/logs/` files may contain data fragments: look before you share.

## Repeat after milestone 4

(Done once in the sandbox lab, see LAB-RESULTS.md; repeat on real VMs.) Milestone 4 adds the review, progress and finish screens, the cutover approval in the UI
(second confirmation, tied to the run, single use, terminal approval kept), the downtime
figure (measured from stopping the first old app until the new apps pass their health checks),
the opt-in DNS check, and "Edit first". After it lands, run this whole runbook again on **fresh**
servers and add to it:

- Approve the cutover from the page, and again from the terminal.
- Try to reuse an approval for a second run: it must be refused.
- The downtime figure appears only when verification passed, and not when you make it fail.
- The DNS check does nothing until you switch it on.
- "Edit first" refuses lines with secrets and invalid YAML.

## Optional: pairing (milestone 6)

Try it once on your VMs: `hopover pair start` on NEW (or `hopover watch --pair` and "Open pairing"), open the port
in NEW's firewall, run `hopover scan --pair-to NEW_IP:8686` on OLD, paste the code. Check: the report arrived
(mode 0600), the fingerprints match, the Old server panel says "Reporting", a second use of the same code is
refused, "Close pairing" stops the old side, and the port is closed afterwards (`nc -vz NEW_IP 8686`).

## Windows with Multipass: finish the rehearsal from one window

After step 12, `rehearsal\finish-on-windows.ps1` does the pairing test and collects the evidence from a single
PowerShell window (it drives both VMs with `multipass exec`; it deletes nothing):

```powershell
powershell -ExecutionPolicy Bypass -File .\rehearsal\finish-on-windows.ps1
```

It prints `PASS`/`FAIL` per check (matching fingerprints, report received with mode 600 and identical hash, the
used code refused, the port closed again) and saves `evidence-new.txt` and `evidence-old.txt` next to you.

## Windows with Multipass: the whole thing, driven by a browser

`rehearsal\e2e\run-on-windows.ps1` runs the rehearsal end to end without any clicking: a headless Chromium on
hop-new opens the pages and presses the buttons.

```powershell
powershell -ExecutionPolicy Bypass -File .\rehearsal\e2e\run-on-windows.ps1
```

It rolls the previous migration back, then: scan on OLD, the **selection page** (blocked save, Scan again keeps
ticks, Save, the fingerprint on the page equals OLD's real host key), `generate`, `prepare`, the first copy,
the **review screen** (broken YAML and a secret refused, apply, undo, DNS switch), **pairing from the page**
(code shown once, fingerprints equal, report received, "Reporting", phone width, Close stops the agent, the
port is closed), and the **cutover with both approvals from the page** (wrong word keeps the button disabled,
stale messages gone, Finish with downtime). Last, the same data checks as step 8 (`check-new.sh`).
Screenshots and `all-results.txt` come back in `e2e-shots\`. About 10 to 15 minutes the first time (Chromium).
It is a rehearsal tool: it deletes no VM, but it does stop and restart the rehearsal apps on both.
