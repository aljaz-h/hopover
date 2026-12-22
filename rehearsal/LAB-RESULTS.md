# Rehearsal in a sandbox lab: results

Two servers on one machine (see `lab/README.md`): real systemd, sshd, Docker 29, cron, rsync,
PostgreSQL 16 (in Docker) and SQLite, talking over a real (virtual) network. Data: 20 000
PostgreSQL rows without a primary key, 20 000 SQLite rows, a 100 MiB random file, a 60 MiB file
written after the first copy, three kinds of job. This was **not** a real provider and did **not**
use real Nginx Proxy Manager; see "Not exercised".

## Ran and passed

| Runbook step | Result |
|---|---|
| 2 scan on the real server; selection page (blocked save, Scan again keeps ticks, nothing marked New, no Canary in report/selection, generate command) | pass, no console errors |
| 3 generate, SSH key from NEW to OLD, host key pinned | pass |
| 4 prepare | pass |
| 5 Ctrl-C during the first copy, resume | pass (after fixing the helper, below) |
| 7 SIGKILL during `cut-final-sync`, resume | pass, `verification passed` |
| 8 check-old / check-new | all PASS: exact row counts, sha256 of content, WAL SQLite integrity, no secret anywhere |
| 9 rollback, both sides | pass after fixing two bugs (below) |
| 10 second cutover; Ctrl-C during the PostgreSQL restore | pass, exact counts (nothing doubled) |
| 12 enable-jobs, backup job writes | pass after a fix (below) |
| 13 evidence collected | nothing refused |

## Bugs found by the real run, all fixed with tests

1. **Rollback restarted only the first stopped container.** `ssh` inside a `while read` loop
   swallowed the loop's input. After rollback only the database ran again on OLD. The fake `ssh`
   in the tests did not read stdin; it now does, and a test checks every container restarts.
2. **Rollback after `enable-jobs` left the jobs active on NEW**, so both servers would have run
   backups. Rollback now removes exactly what `enable-jobs` installed (marker file; timer
   disabled and stopped, files removed). Test and a kit check added.
3. **A ticked backup folder (`/srv/backups`) was neither copied nor mentioned**, so the backup job
   failed on NEW with "Directory nonexistent". It is now copied when ticked. Test and kit check added.
4. Kit: the interrupt helper counted skipped steps from other phases (false FAIL), and
   `check-new.sh` mis-read "container missing" on Docker 29 (false FAIL). Both fixed.

## Not exercised (still needs your VMs, or a later run)

- **Real Nginx Proxy Manager** (step 11 and the NPM identity): Docker Hub refused further anonymous
  pulls (HTTP 429) from this shared address. `jc21/nginx-proxy-manager:2.11.3` and `redis:7-alpine`
  were stand-ins (an nginx image under those names), so the NPM API plan/apply/undo is untested
  against the real thing.
- The worker image's base was a Debian-based stand-in tagged `alpine:3.20`, because the Alpine
  mirror is not reachable from the sandbox. The migration copies that image exactly (checked).
- NEW's `postgres:16` and `nginx` images were loaded from OLD with `docker save`, because of the
  same rate limit, so the script's own `docker pull` path ran only in the `prepare` retry that hit
  the 429 (it failed cleanly and resumed).
- A provider's real network, real latency, a real public IP, DNS, and Multipass itself.
- Real DNS lookups (the lab has no DNS): the check was only toggled on and off.
- A real Nginx Proxy Manager through the page.

## Milestone 4 run (new page against the lab servers)

Passed: approve cutover and start from the page (wrong word keeps the button disabled), downtime
figure shown only after verification, failed verification shows no figure and "Not finished yet",
rollback then a second run: the old approval is refused (409 other_run), a terminal answer works and
is recorded, no approval files left, Edit first refused broken YAML and a secret, apply, undo,
DNS toggle off by default, mobile widths with no horizontal scroll, no console errors.
Real bugs found by the run and fixed: the page still showed "Verified" after a rollback; the review
view crashed on a variable used before it was set; applying changes failed when the root is `/`;
the apply button did not update after "Select all"; a failed verification was labelled "Interrupted".
Screenshots: docs/screenshots/m4/.

## Milestone 6 run (paired mode, lab servers)

Passed: `scan --pair-to` and `pair join --report` delivered the report (identical content, mode 0600, an existing
report is never replaced); live container states on the page ("Reporting"), including the old apps going to
"exited" during a cutover; a stale code from an earlier pairing is refused by the certificate pin before any
byte is sent; a typo is caught locally; a reused code is refused; three wrong proofs burn the code and close
the port; a silent old server shows "Quiet" and the list falls back to the SSH check; a cut TCP connection
(`ss -K`) resumes by itself; "Close pairing" ends the old side's agent for good; reload never shows the code
again; mobile width has no sideways scroll. A raw capture on the bridge (52 KB) contained none of the
container names, hostnames, addresses, "docker" or the code.
Found and fixed by the run: the agent retried forever after pairing was closed (now a goodbye frame ends it,
and it gives up after 10 minutes unreachable); the join command was cut off in the side panel.
Not exercised: real firewalls and NAT, real latency, a real network attacker, the 10-minute expiry on the page
(unit-tested with a short TTL), both servers having different host names (the lab's are both "vm").
Screenshots: docs/screenshots/m6/.

## After the code and security review

Fixed, each with a test that fails on the old code (mutation-checked): a newline in the report's
`generated_at` could add a line to the root script (the report is now refused unless that field is a
time, and the value is also passed through `safeComment`); case-insensitive IP/domain replacement used
offsets from a lower-cased copy; the command output cap never applied; replacing the word SCRIPT
rewrote paths and names containing it; applying twice to one file broke Undo; a stale `.hopover-bak`
could be restored over newer content; Undo ignored write errors; user-level systemd timers were handled
as system timers (now a manual item); change ids were reused after "Check again"; remote rsync paths went
through a shell on old rsync versions (`-s` now); `review undo` ignored the plan's root.

Re-run in the lab with the rebuilt binary: regenerated `migrate.sh`, `rsync -s` copied paths with a space
and with `;touch ...;` over the real SSH wrapper without running anything, rollback and a full cutover
verified, and the page's review flow (edit refused for broken YAML and for a secret, apply, undo, DNS
off by default) behaved as before, with ids continuing after the applied ones.

## First run on two real virtual machines (Windows 11, Multipass/Hyper-V)

Found on the first VM run, then fixed:

- **sqlite3 was not installed on NEW.** `migrate.sh prepare` never installed it, so the final
  verification silently skipped the SQLite integrity check (it only runs `if command -v sqlite3`),
  and `check-new.sh` failed its SQLite lines. Fix: `prepare` installs `sqlite3` whenever a SQLite
  file is selected (test: `TestSqlite3IsInstalledOnlyWhenASqliteFileIsSelected`), and `check-new.sh`
  says up front when `sqlite3` is missing.
- **Windows line endings.** A clone on Windows turned the scripts into CRLF. Fix: `.gitattributes`.
- On very fast VMs the helper's 2 s delay can land after `copy-first`; use delay `0` (the run then
  passes). That is the helper's timing, not a Hopover fault.
- **The "INTERRUPTED" explanation was hidden.** A Ctrl-C during a step whose output goes to a log
  file (for example `docker compose up`) printed its explanation into `logs/docker.log`, not the
  terminal, because bash runs the signal handler while the step's redirect is still in force.
  `events.log` was right, so the watch page was unaffected. Fix: the runtime keeps the terminal on
  fd 3 and the signal and error handlers write there (test:
  `TestInterruptDuringARedirectedDockerCommandStillExplainsOnTheTerminal`, which failed before the fix).

### Results of the real-VM run (two Ubuntu 24.04 VMs, Multipass on Hyper-V, 2026-12-21)

| Step | Result |
|---|---|
| 2 scan and select (13 of 20 items, 148 MiB) | pass |
| 4 prepare | pass |
| 5 interrupted first copy resumes | pass (delay 0 needed on fast VMs) |
| 7 cutover killed at `cut-final-sync` resumes | pass |
| 8 check-old / check-new | pass after installing sqlite3 (finding, fixed) |
| 9 rollback, both sides | pass |
| 10 second cutover, interrupted restore, exact counts (20 000 rows, none doubled) | pass |
| Cutover approved from the page (the start question) and from the terminal | pass |
| 11 review plan / apply / undo against a real Nginx Proxy Manager 2.11.3 | pass (needs `--old-ip` on VMs; login now checked before the first question) |
| 12 enable-jobs, backup run | pass |
| Pairing: same fingerprint both sides, report 0600 and identical, used code refused, port closed | pass |
| Evidence collected, no canary secret in it | pass |

Observed, not a defect: stopping the three app containers took about 35 s (Docker's 10 s stop timeout, one
after another, for a worker that ignores SIGTERM), which is most of the 1 min 2 s downtime on the Finish page.
Not covered: provider networking and firewalls, real DNS, the 10-minute expiry on the page (unit-tested),
different host names on the two machines.

## Browser end-to-end on two real VMs (Multipass / Hyper-V)

`rehearsal/e2e/run-on-windows.ps1` drives selection, progress, pairing, cutover (both approvals typed in the page) and review with a headless Chromium on NEW, then runs the same data checks as the manual rehearsal. Final run: **46 browser checks PASS, 0 FAIL; check-new 26 PASS, 0 FAIL.**

Bugs this found: "Scan again" as a normal user replaced a good report with one that had no running containers (now off without root); earlier runs also exposed harness mistakes (review is only applicable after the cutover's final copy, `watch` needs the state folder, stale binaries).

## After the page rework ("Do this now", what was verified, manual work)

Sandbox lab only (two containers with systemd, Docker and ssh; not run again on real VMs): selection, generate,
prepare, copy, pairing, cutover approved in the page, review, with the browser driver. **0 FAIL; check-new 26 PASS.**
`tools/shots/watch.js` checks the states a good run never shows: a failed step, a script made from a scan without
running containers (must never say "Verified"), checks that could not be made, and a phone-sized screen.
