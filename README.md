# Hopover

Hopover scans an old Ubuntu/Debian (x86-64) VPS, shows what has to move, and
(in later milestones) generates a resumable migration script.

**Status: milestones 1 and 2.** `hopover scan` is read-only: it prints a summary
and writes a JSON report. `hopover select` serves a localhost-only page where
you choose what to move and see warnings. Nothing is migrated, stopped,
changed or deleted.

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
ssh -L 8484:127.0.0.1:8484 user@old-server   # then open http://127.0.0.1:8484/
```

The page lists projects, databases, Nginx Proxy Manager, volumes, jobs and
backups with sensible defaults (orphaned volumes, low-confidence backups and
manual containers start unselected). Warnings update as you tick items:
missing volumes or databases, unselected dependents, local builds
(uncommitted changes cannot be ruled out), orphaned volumes, credentials you
must supply, Portainer stacks, unpinned image versions. A warning can offer a
"Select ..." button that adds what is missing. Errors block saving.

Safety: it listens on loopback only (any other `--addr` is refused), checks the
Host and Origin headers, requires a random per-run token on every POST, sends
a strict CSP, renders report data as text only, and writes only the selection
file (mode 0600, symlinks refused). It never touches the server it describes.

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
