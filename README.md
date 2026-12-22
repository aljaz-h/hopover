<p align="center">
  <img src="docs/brand/banner.png" alt="Hopover: move from one VPS to another, step by step." width="720">
</p>

<p align="center">
  <b>Scan an old server, choose what moves, and run a resumable migration on the new one.</b><br>
  One static Go binary · Ubuntu and Debian x86-64 · web UI embedded, localhost only
</p>

---

Hopover looks at an old Ubuntu or Debian VPS, shows you everything that would
have to move (Docker Compose projects, PostgreSQL, SQLite, Nginx Proxy Manager,
volumes, cron jobs, backups), warns you about what could go wrong, and writes a
**resumable script** that you run on the new server. The script pulls from the
old server over temporary, host-key-pinned SSH.

> **Status.** The scanner, selection page, script generator and config review
> are built and tested against fixtures. **They have not yet been run on real
> servers.** Rehearse on two disposable VPSs first: see [`rehearsal/`](rehearsal/RUNBOOK.md).

<p align="center">
  <img src="docs/img/select.png" alt="The Hopover selection page: total size, per-project sizes, project cards, and warnings." width="900">
</p>

## How it works

```mermaid
flowchart LR
    A["<b>1 Scan</b><br>old server<br>read-only"] --> B["<b>2 Select</b><br>old server<br>web page + warnings"]
    B --> C["<b>3 Generate</b><br>writes migrate.sh"]
    C --> D["<b>4 Migrate</b><br>new server<br>copy, cutover, verify"]
    D --> E["<b>5 Review</b><br>new server<br>IP and domain changes"]
```

| Step | Command | Changes anything? |
|---|---|---|
| Scan | `hopover scan` | No. Strictly read-only; writes a JSON report. |
| Select | `hopover select` | Writes only a selection file. |
| Generate | `hopover generate` | Writes `migrate.sh`. Contacts no server. |
| Migrate | `./migrate.sh …` on the new server | Yes, as listed [below](#running-the-migration-script). |
| Review | `hopover review plan / apply / undo` | Only the changes you approve one by one. |
| Pairing | `hopover pair start` / `join` | Opens one TCP port on the new server while a code is live; carries the report and container states only. |
| Migration page | `hopover watch` | Yes, on the new server only: review changes you confirm, and approves the cutover/start questions. |

## Quick start

```bash
# build
go build -trimpath -ldflags "-s -w -X main.version=0.1.0" -o hopover ./cmd/hopover

# on the OLD server
sudo ./hopover scan --out report.json
sudo ./hopover select --report report.json --out hopover-selection.json
```

(Without sudo the page works too, but "Scan again" is off: a scan without root cannot see Docker.)

`select` prints a one-time link and the complete tunnel command for this server. Run that
command on your own computer, leave it open, then open the link in your browser:

```bash
ssh -L 8484:127.0.0.1:8484 user@old-server
```

After you press **Save selection**, the page shows the exact command to run next:

```bash
./hopover generate --report report.json --selection hopover-selection.json \
  --old-host OLD_IP --ssh-key /root/hopover_key \
  --old-host-fingerprint SHA256:... --out migrate.sh
```

`go.mod` pins Go 1.27.0 (fetched automatically by Go 1.21 or newer). The binary is
static (`CGO_ENABLED=0`). Run the tests with `go test -race ./...`.

## Safety rules

These hold in every command and are covered by tests.

- **Never deletes data on the old server.** Apps are stopped and jobs disabled there only at cutover, and `rollback-old` undoes both.
- **The scan is read-only.** Files are opened with `O_NOFOLLOW`; commands run only if the full argument pattern is on the [allowlist](#the-scan); no database connections; `git` is never run.
- **Localhost only.** Any non-loopback `--addr` is refused. Reach the page through an SSH tunnel.
- **No secrets in reports, logs or scripts.** Environment values are recorded by name only, known secret patterns fail the scan, high-entropy values are redacted.
- **Config changes only after you approve a before/after diff**, and never on lines that hold secrets.
- **Test copies never run scheduled jobs.** Jobs are saved on the new server and installed only by `enable-jobs`.
- **"Verified" means something was verified.** If projects are selected but none of their apps was started, verification fails. Checks that could not be made are listed as not checked.
- **Every step is resumable.** A failed run says which step failed; run the same command again.

## The selection page

<p align="center">
  <img src="docs/img/blocked.png" alt="A blocked selection: a project is selected without its database; the warning offers a Select button." width="900">
</p>

The page lists projects (with sizes), databases, Nginx Proxy Manager, volumes,
jobs and backups, with sensible defaults. Orphaned volumes, low-confidence
backups and containers started by hand are off until you choose them.
Warnings update as you tick items. An error such as "this project needs its
database" blocks saving, and the warning offers a button that selects what is
missing.

<table>
<tr>
<td width="62%" valign="top">

- **Save selection** writes the selection file, then shows the exact next command. Nothing is generated or run from the page.
- **Scan again** repeats the same fixed, read-only scan, only when you click, one at a time. A failed scan keeps the previous report. Your choices are kept by item ID; new items are marked *New* and left unselected.
- **Lost link?** Press Enter in the terminal where `select` runs (or `kill -USR1 <pid>`) for a new one.
- Every status carries a word and a symbol, never colour alone. It is keyboard accessible and responsive.

</td>
<td valign="top">
<img src="docs/img/saved.png" alt="After saving: the command to run next, with a Copy button." width="300">
</td>
</tr>
</table>

<details>
<summary><b>Access and security of the page</b></summary>

- One-time link that works once and expires after 10 minutes unused.
- HttpOnly, SameSite=Strict session cookie; it ends 30 minutes after the page was closed, and after 8 hours at most.
- CSRF token on every POST; Host and Origin checks against DNS rebinding.
- Strict Content-Security-Policy with no inline script or style, `Referrer-Policy: no-referrer`, `Cache-Control: no-store`.
- Fonts (Poppins, JetBrains Mono) and all assets are embedded; the page loads nothing from outside.
- Report data is rendered as text only. Writes only the selection file (mode 0600, symlinks refused) and, after Scan again, the report (atomic rename, mode 0600).
- Flags: `--report`, `--out`, `--addr` (loopback only), `--no-scan`, `--compose-dir` (repeatable; use the same ones as for `scan`).

</details>

## The scan

```bash
sudo ./hopover scan --verbose --out report.json
./hopover scan --root /mnt/copy-of-old-disk      # no commands are run
./hopover scan --no-sizes                        # skip `du` on huge disks
./hopover allowlist                              # every command the scan may run
```

Flags: `--root`, `--out` (default `hopover-report.json`, `-` = no file),
`--format text|json`, `--no-sizes`, `--verbose`, `--max-depth`, `--max-entries`,
`--max-file-bytes`, `--size-timeout`, `--compose-dir` (repeatable). Search roots:
`/home /srv /opt /root /var/www` plus `--compose-dir`.
Exit codes: `0` complete, `1` error, `2` partial (see `scan.partial` in the report).

<details>
<summary><b>What it reports</b></summary>

Compose projects (files, overrides, `.env` names, volumes, bind mounts with
numeric UID/GID, external networks, images with exact running version and digest,
local builds with git commit and an uncommitted-changes warning), Portainer
stacks, plain `docker run` containers, PostgreSQL (container and host), SQLite
files (by header, with `-wal`/`-shm`/`-journal`), Nginx Proxy Manager, cron jobs,
systemd timers, scripts and the tools and credentials they use, backups (with
reasons and confidence), orphaned volumes, listening ports, IPv4 and IPv6
addresses, disk usage, and an `attention` list for manual items. The JSON schema
is in `internal/report/types.go` (`schema_version` 1).

</details>

<details>
<summary><b>Backup confidence</b></summary>

- **high**: a strong tool (pg_dump, pg_dumpall, sqlite3, restic, borg, rclone) is scheduled by cron or a timer.
- **tar, rsync, zip, 7z and scp alone are never high.** They need another signal: a backup-like name, destination or dated output.
- Everything else is medium or low; low-confidence finds are summarised as a count.

</details>

<details>
<summary><b>Scan safety details</b></summary>

- Symlinks are never followed out of the root; depth, entry count and file size are limited.
- Commands run by absolute path of a root-owned binary, with a clean environment, no stdin, a timeout and an output cap.
- With `--root` other than `/`, no commands run and the affected sections are marked partial.
- Container commands, labels, healthchecks, errors and logs are scrubbed. Image digests, IDs, commit hashes and UUIDs are exempt from the entropy check.
- The report is written with mode 0600.

</details>

## Running the migration script

```bash
./hopover generate --report report.json --selection hopover-selection.json \
  --old-host OLD_IP --old-user root --ssh-key /root/hopover_key \
  --old-host-fingerprint SHA256:... --out migrate.sh
```

The fingerprint is required. Get it on the old server with
`ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub`. Create a temporary key on the
new server, add its public half to the old server's `authorized_keys`, copy
`migrate.sh` over, and run it there as root.

| Command | What it does | Old server |
|---|---|---|
| `prepare` | OS, arch, disk, port and SSH checks; installs rsync and Docker; creates external networks; pulls exact images by digest (locally built images are copied with `docker save`/`load`) | untouched |
| `copy` | first rsync of project folders, bind mounts and named volumes; job definitions saved, not installed | read-only |
| `cutover` | asks to confirm; disables the selected jobs, stops the selected containers (dependents first), `pg_dumpall`, final rsync, restores PostgreSQL, starts services in dependency order, verifies | stops containers and disables jobs only |
| `rollback-old` | stops the copies started on the new server, restarts what cutover stopped on the old one, restores the jobs exactly as saved, and clears the cutover steps so a second cutover starts afresh | undoes the above |
| `enable-jobs` | installs the saved cron jobs and timers here, after you tested | untouched |
| `start`, `verify`, `status`, `reset-step ID` | re-run parts, list finished steps | |

Steps are recorded under `/var/lib/hopover/done`; finished steps are skipped on a
re-run. `--delete` only removes files on the **new** server during the final sync, and never in a
folder or volume that already had files there before the migration. System paths (accounts, sudo, ssh
keys, cron, network, systemd) are never copied, even when a container mounts them.
The script pins the old server's SSH host key, holds no secret values, refuses to
start a second run while one is active, and never enables scheduled jobs by itself.
Anything it will not do (Portainer stacks, `docker run` containers, host
PostgreSQL, a stopped database's raw files) is listed as **MANUAL** when you
generate and again at the end of a run.

## Reviewing IP and domain changes

Run on the **new** server once the files are in place:

```bash
./hopover review plan --report report.json --selection hopover-selection.json \
  --new-ipv4 NEW_IPV4 [--new-ipv6 NEW_IPV6] [--domain old.example=new.example] \
  [--npm-url http://127.0.0.1:81 --npm-credentials-file /root/npm-login]
./hopover review apply --plan hopover-changes.json     # asks about every change
./hopover review undo  --plan hopover-changes.json
```

`plan` is read-only. It finds the old public IPs (and optional domain pairs) in
the selected projects' text files and, through the admin API, in Nginx Proxy
Manager proxy hosts, redirections and streams, and prints a before/after for
every hit plus the DNS records to set. Hopover never changes DNS.

`apply` shows each change again and writes it only if you say yes. It re-checks
that the line still equals the "before", backs the file up once as
`name.hopover-bak`, replaces it atomically with the same mode and owner, and can
undo. Lines with secrets, and domain changes on NPM hosts with a certificate, are
shown as MANUAL and never applied. NPM credentials come from a mode-600 file or
`HOPOVER_NPM_EMAIL`/`HOPOVER_NPM_PASSWORD`, never the command line; the API URL
must be loopback.

## Paired mode (optional)

`hopover pair start` / `hopover watch --pair` on the new server and `hopover pair join --to NEW_IP:8686`
(or `hopover scan --pair-to NEW_IP:8686`) on the old one link the two with a one-time code over an encrypted,
pinned TLS connection. The old server sends its report and read-only container states; it never runs anything
the new one sends. Details and limits: [docs/PAIRING.md](docs/PAIRING.md).

## The migration page (`hopover watch`)

```bash
sudo ./hopover watch --report hopover-report.json --selection hopover-selection.json \
     --new-ipv4 NEW_IP --old-ip OLD_IP     # from your computer: ssh -L 8585:127.0.0.1:8585 root@NEW
```

It prints a one-time link (press Enter for a new one). The page runs only on the new
server, behind the same session, CSRF, CSP and Host/Origin checks as the selection page.

Every page starts with one box, **Do this now**: what to do, the command, and whether it runs on
the OLD or the NEW server.

- **Migrate** (step 2): what will be stopped and started, shown before you approve; the work Hopover
  leaves to you; each step, rsync progress, a redacted log tail, the old server's containers.
  When the script asks for the cutover or start answer, the page offers a second confirmation
  (type the word). The approval is tied to this run and this question, works once, and the
  terminal answer keeps working. Rollback and enable-jobs are terminal-only.
- **Review** (step 3): before/after cards for every old address or domain found in the copied
  config. Nothing changes until you confirm. "Edit first" changes only the replacement text,
  refuses lines with secrets and YAML that would stop parsing. Undo restores the backups.
  Changes can be applied only after the cutover's final copy, which would overwrite them.
  The DNS check is off until you switch it on and looks up only the names in the plan.
- **Finish** (step 4): what was verified and what could not be checked; downtime measured on the new server's clock from just before the first old
  app is stopped until verification passes (no figure if it fails), what is left for you, and the
  rollback command.

## Rehearsal

[`rehearsal/`](rehearsal/RUNBOOK.md) is a kit for proving the whole flow on two
disposable VPSs before touching a real one, including the parts that go wrong:

- `seed-old.sh` builds a realistic old server: Compose apps with PostgreSQL (20 000 fixed rows, no primary key) and a live-writing SQLite worker, a locally built image, Nginx Proxy Manager, a `docker run` container, all three kinds of job (cron line, systemd timer, `cron.daily` script), a 300 MiB file, and fake canary secrets. It refuses to run without `--i-am-on-a-throwaway-server`.
- `interrupt-test.sh` stops a migration step with Ctrl-C or a hard kill, checks what that left behind, resumes with the same command and checks it finishes.
- `check-old.sh` and `check-new.sh` verify the result by exact count and sha256, after cutover, after **rollback** (the old server must be byte-for-byte as seeded) and after a **second cutover** (nothing doubled).
- `evidence.sh` collects diagnostics and refuses to print anything if a canary secret appears.

The runbook has the step-by-step, expected output and a results table. It has not been run on real servers yet.

## Roadmap

| | Milestone | State |
|---|---|---|
| 1 | Scanner with JSON report | Built, tested |
| 2 | Selection page with warnings | Built, tested |
| 3 | Migration script (pre-flight, copy, cutover, verify, resume) | Built, tested with fake binaries; not run on real servers |
| 4 | Config review in the UI, progress and finish screens | CLI built; UI screens to do |
| 5 | Rehearsal between two disposable servers | Kit ready; not yet run |
| 6 | Paired mode with one-time code, encrypted connection, live progress | Read-only watcher built; pairing to do |

## Known limits

Compose merging is approximate (`include` and `extends` are not followed; no
`docker compose config`, since it prints secrets). Rootless or non-default Docker
sockets are unsupported. Files can change during the scan (no TOCTOU protection).
The entropy check can produce false positives; the value is redacted and a
warning is added.

## Development

```bash
go test -race ./...                         # all tests
go test ./internal/scan -update             # refresh golden files after an intended change
go build -o shots ./tools/shots             # the selection page with a scripted scan
node tools/shots/shots.js ./shots docs/screenshots   # screenshots of every state
node tools/shots/watch.js ./hopover docs/screenshots # the migration page: checks and screenshots of every state
```

The logo and banner are in [`docs/brand/`](docs/brand/). Fonts are Poppins and
JetBrains Mono under the SIL Open Font License (licences are in
`internal/web/assets/fonts/`).

## Licence

Hopover is released under the [MIT License](LICENSE). The bundled fonts keep their own licence (SIL OFL).
