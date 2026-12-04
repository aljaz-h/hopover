# Hopover

Hopover scans an old Ubuntu/Debian (x86-64) VPS, shows what has to move, and
(in later milestones) generates a resumable migration script.

**Status: milestones 1 to 4 and 6 built; milestone 5 (rehearsal kit) ready, not yet run on real servers.** `hopover scan` is read-only: it prints a summary
and writes a JSON report. `hopover select` serves a localhost-only page where
you choose what to move and see warnings. `hopover generate` writes a resumable
migration script that you run on the NEW server. The three commands above
never change any server; only the generated script does, and only as described below.

## Build and test

```bash
go build -trimpath -ldflags "-s -w -X main.version=0.1.0" -o hopover ./cmd/hopover
go test -race ./...
```

`go.mod` pins Go 1.27.0; with Go ≥ 1.21 the toolchain is fetched automatically.
The binary is static (`CGO_ENABLED=0`). Refresh golden files after an intended
output change with `go test ./internal/scan -update` and review the diff.

## Usage

```bash
sudo ./hopover scan --verbose --out report.json
./hopover scan --root /mnt/copy-of-old-disk      # no commands are run
./hopover scan --no-sizes                        # skip `du` on huge disks
./hopover allowlist                              # every command the scan may run
```

Flags: `--root`, `--out` (default `hopover-report.json`, `-` = no file),
`--format text|json`, `--no-sizes`, `--verbose`, `--max-depth`,
`--max-entries`, `--max-file-bytes`, `--size-timeout`, `--compose-dir`
(repeatable). Search roots: `/home /srv /opt /root /var/www` plus `--compose-dir`.

Exit codes: `0` complete, `1` error, `2` partial (some sections could not be
collected; see `scan.partial` in the report).

## Choosing what to move (milestone 2)

```bash
./hopover select --report report.json --out hopover-selection.json
# from your own computer:
ssh -L 8484:127.0.0.1:8484 user@old-server
```

`select` prints a one-time link such as `http://127.0.0.1:8484/?t=...`; open it
in your computer's browser through the tunnel. The link works once and expires
after 10 minutes unused. Sessions end after 30 minutes idle (8 hours at most).
**Lost the link or the page says the session ended?** Press Enter in the terminal
where `select` runs (or `kill -USR1 <pid>`, the pid is printed) for a new one.

The page lists projects (with sizes), databases, Nginx Proxy Manager, volumes,
jobs and backups with sensible defaults (orphaned volumes, low-confidence
backups and manual containers start unselected). Warnings update as you tick
items: missing volumes or databases, unselected dependents, local builds
(uncommitted changes cannot be ruled out), orphaned volumes, credentials you
must supply, Portainer stacks, unpinned image versions. A warning can offer a
"Select ..." button that adds what is missing. Errors block saving.

* **Scan again** runs the same fixed, read-only scan as `hopover scan` on this
  server, only when you click it, one at a time, with nothing from the browser in
  the command. A failed scan keeps the previous report. Your choices are kept by
  item ID; items that first appear are marked *New* and left unselected, and
  items that vanished are listed. Turn it off with `--no-scan`; pass the same
  `--compose-dir` values you used for `scan`. It is disabled when the report is
  from another host.
* **Save selection** writes the selection file and then shows the exact
  `./hopover generate ...` command to run next. Nothing is generated or run from
  the page. Values Hopover cannot know (old server IP, host key fingerprint) show
  as `REPLACE_...` placeholders.
* The steps 2 to 5 in the header are shown as not available yet; each states
  which server it will use.

Safety: loopback only (any other `--addr` is refused); Host and Origin checks;
one-time link, HttpOnly SameSite=Strict session cookie, and a CSRF token on every
POST; a strict CSP with no inline script or style; `Referrer-Policy: no-referrer`
and `Cache-Control: no-store`; report data is rendered as text only; fonts and
all assets are embedded and nothing is loaded from outside. It writes only the
selection file (mode 0600, symlinks refused) and, after "Scan again", the report
(atomic rename, mode 0600). The `watch` page (milestone 6) is not yet on this
design or login; that comes with milestone 4.

Screenshots of every state: `node tools/shots/shots.js <shots-binary> docs/screenshots`
(build with `go build -o shots ./tools/shots`).

## Generating and running the migration script (milestone 3)

```bash
./hopover generate --report report.json --selection hopover-selection.json \
  --old-host OLD_IP --old-user root --ssh-key /root/hopover_key \
  --old-host-fingerprint SHA256:... --out migrate.sh
```

Nothing is contacted when generating. The fingerprint is required: get it on
the old server with `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub`. Create a
temporary key on the new server, add its public half to the old server's
`authorized_keys`, copy `migrate.sh` over and run as root:

| Command | What it does | Old server |
|---|---|---|
| `prepare` | OS/arch/disk/ports/SSH checks, installs rsync + Docker, creates external networks, pulls exact images (by digest; locally built images are copied exactly with `docker save`/`load`) | untouched |
| `copy` | first rsync of project folders, bind mounts, named volumes; job definitions saved but not installed | read-only |
| `cutover` | asks to confirm; disables the selected jobs, stops the selected containers (dependents first), `pg_dumpall`, final rsync, restores PostgreSQL, starts services in dependency order, verifies | stops containers and disables jobs only |
| `rollback-old` | restarts what cutover stopped and restores the jobs | undoes the above |
| `enable-jobs` | installs the saved cron jobs and timers here, after you tested | untouched |
| `start`, `verify`, `status`, `reset-step ID` | re-run parts, list finished steps | |

Every step is recorded under `/var/lib/hopover/done`. If a step fails the
script says which one; run the same command again and finished steps are
skipped. The script never deletes anything on the old server (`--delete` only
removes files on the new server during the final sync), pins the old server's
SSH host key, holds no secret values, and never enables scheduled jobs on the
new server by itself. Anything it will not do (Portainer stacks, `docker run`
containers, host PostgreSQL, a stopped database's raw files) is listed as
MANUAL when you generate and again at the end of a run.

## Reviewing IP and domain changes (milestone 4)

Run on the NEW server after `copy`/`cutover`, once the files are in place:

```bash
./hopover review plan --report report.json --selection hopover-selection.json \
  --new-ipv4 NEW_IPV4 [--new-ipv6 NEW_IPV6] [--domain old.example=new.example] \
  [--npm-url http://127.0.0.1:81 --npm-credentials-file /root/npm-login]
./hopover review apply --plan hopover-changes.json     # asks about every change
./hopover review undo  --plan hopover-changes.json
```

`plan` is read-only. It looks for the old server's public IPs (from the report,
plus `--old-ip`) and any `--domain` pairs in text files of the selected
projects and, through the admin API, in Nginx Proxy Manager proxy hosts,
redirection hosts and streams. The IP changes on every migration, so
`--new-ipv4` is required; domain changes are optional. It prints a
before/after for every hit and the DNS records you need to set (Hopover never
changes DNS).

`apply` shows each change again and changes it only if you answer yes (or list
its id in `--approve`; it refuses to run unattended without that). Before
writing it re-checks that the line or NPM field still equals the "before"; if
not, nothing is written. Files are backed up once as `name.hopover-bak` and
replaced atomically with the same mode and owner; NPM fields are patched and
re-read. Lines that hold a secret, and domain changes on NPM hosts that have a
certificate, are shown as MANUAL and never applied.

The NPM login is read from a mode-600 file (email on line 1, password on
line 2) or `HOPOVER_NPM_EMAIL`/`HOPOVER_NPM_PASSWORD`, never from the command
line. The API URL must be loopback; the token stays in memory.

## Live progress (milestone 6)

While `migrate.sh` runs on the new server, start the watcher in another terminal:

```bash
sudo ./hopover watch            # then, from your computer: ssh -L 8585:127.0.0.1:8585 root@NEW
```

`http://127.0.0.1:8585/` shows every step as pending / running / done / failed
(with the file or folder being copied, the rsync percentage, speed and time
left), a log tail, and the **paired old server's** container states
(`running` / `exited`), so you can see cutover stop the old apps. It is
read-only and localhost-only: it has no start/stop/change controls and no POST
routes, and the only thing it ever runs on the old server is the single fixed
command `docker ps -a` through the script's host-key-pinned SSH wrapper. It
reads the script's state directory (`steps.tsv`, `events.log`, `run.pid`, the
log), refuses symlinks, and scrubs log lines before showing them. The script
itself now refuses to start a second run while one is active, so a cutover
cannot be launched twice by mistake.

## Rehearsal between two fresh servers (milestone 5)

`rehearsal/` holds a kit for proving the whole flow on two disposable VPSs before
touching a real one: `seed-old.sh` builds a realistic old server (Compose apps
with PostgreSQL and a live-writing SQLite worker, a locally built image, Nginx
Proxy Manager, a `docker run` container, a cron backup, fake canary secrets),
`check-old.sh` and `check-new.sh` verify the result, and `RUNBOOK.md` is the
step-by-step with expected output, a rollback test and a results table.
`seed-old.sh` refuses to run without `--i-am-on-a-throwaway-server`.

## What it reports

Compose projects (files, overrides, .env names, volumes, bind mounts with
numeric UID/GID, external networks, images with exact running version/digest,
local builds with git commit and an uncommitted-changes warning), Portainer
stacks, plain `docker run` containers, PostgreSQL (container and host),
SQLite files (by header, with -wal/-shm/-journal), Nginx Proxy Manager,
cron jobs, systemd timers, scripts and the tools/credentials they use,
backups (with reasons and confidence), orphaned volumes, listening ports,
IPv4/IPv6 addresses, disk usage, and an `attention` list for manual items.

The JSON schema is in `internal/report/types.go` (`schema_version` 1).

## Backup confidence

- **high**: a strong tool (pg_dump, pg_dumpall, sqlite3, restic, borg, rclone)
  is scheduled by cron or a timer.
- **tar / rsync / zip / 7z / scp alone are never high**: they need another
  signal (backup-like name, destination, or dated output). Existing output
  files do not count for these tools.
- Everything else is medium/low; low-confidence finds are summarised as a count.

## Safety model

- Strictly read-only. Files are opened `O_NOFOLLOW`, only regular files;
  symlinks are never followed out of the root; depth, entry count and file
  size are limited.
- Commands run only if the full argument pattern is on the allowlist, by
  absolute path of a root-owned binary, with a clean environment, no stdin,
  a timeout and an output cap. `git` is never run (commits come from `.git`).
- With `--root` other than `/`, no commands run; affected sections are partial.
- No database connections.
- Secrets: environment variables are recorded by name only. Known secret
  patterns make the scan fail; high-entropy values are replaced with
  `[REDACTED]` plus a warning (image digests, IDs, commit hashes, UUIDs are
  exempt). Container commands, labels, healthchecks, errors and logs are scrubbed.
- The report is written with mode 0600.

## Known limits

Compose merging is approximate (`include`/`extends` not followed; no
`docker compose config`, since it prints secrets); rootless or non-default
Docker sockets are unsupported; files can change during the scan (no TOCTOU
protection); the entropy check can produce false positives (the value is
redacted and a warning is added).
