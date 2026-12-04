# Hopover rehearsal: two fresh servers

Goal: prove the whole flow (scan, select, generate, copy, cutover, verify, review, rollback)
on two disposable VPSs before you trust it with a real one. Nothing here touches a real
server. **Both machines are destroyed at the end.**

You need:

- Two fresh Ubuntu or Debian x86-64 VPSs, same provider, **private network or public IPs**
  that can reach each other on SSH. Call them OLD and NEW. About 2 vCPU / 2 GB / 20 GB each
  is plenty. Expect roughly one to two hours and a few cents of hosting.
- Your own computer, to hold the files you copy between them.
- This repository, built: `go build -o hopover ./cmd/hopover` (Go 1.27 downloads itself).

Record anything surprising in the results table at the bottom. A failed step is a
finding, not a failure of the rehearsal.

## 0. Prepare

1. Create OLD and NEW. Note OLD's public IP (`OLD_IP`) and NEW's (`NEW_IP`), and IPv6 if any.
2. Copy `hopover` and the `rehearsal/` folder to both. (`scp -r rehearsal hopover root@OLD:`)
3. On OLD, get the SSH host key fingerprint:
   `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` and note the `SHA256:...` part.

## 1. Seed OLD (on OLD)

```bash
sudo ./rehearsal/seed-old.sh --i-am-on-a-throwaway-server
```

It builds: a Compose project (PostgreSQL 16, nginx, a locally built worker writing to
PostgreSQL and SQLite every 3 s), Nginx Proxy Manager 2.11.3, a `docker run` Redis, a cron
backup with dated output, and fake secrets. Copy `/root/rehearsal-expected.env` and
`/root/rehearsal-canaries.txt` to your computer.

Optional, recommended: tunnel to NPM (`ssh -L 8181:127.0.0.1:81 root@OLD`), open
`http://127.0.0.1:8181`, create the admin user and one proxy host
`rehearsal.example.test` forwarding to `OLD_IP:8081`. This exercises step 8.

## 2. Scan and select (on OLD)

```bash
sudo ./hopover scan --verbose --out report.json
./hopover select --report report.json     # tunnel: ssh -L 8484:127.0.0.1:8484 root@OLD
```

Expect: projects `rehearsal` and `rehearsal-proxy`, PostgreSQL in `rehearsal-db-1`, the SQLite
file, NPM 2.11.3, `legacy-redis` flagged as manual, a high-confidence backup job. Select
everything except `legacy-redis`, save.

**Check:** `grep -c Canary report.json hopover-selection.json` prints 0 for both.

## 3. Generate (on OLD, or anywhere)

On NEW: `ssh-keygen -t ed25519 -f /root/hopover_key -N ''`; add `/root/hopover_key.pub`
to `/root/.ssh/authorized_keys` on OLD (temporary).

```bash
./hopover generate --report report.json --selection hopover-selection.json \
  --old-host OLD_IP --ssh-key /root/hopover_key --old-host-fingerprint SHA256:... \
  --out migrate.sh
```

Read the MANUAL lines it prints. Copy `migrate.sh` to NEW (never commit or share it widely: it
names your hosts and paths, although it holds no secrets).

## 4. Prepare and first copy (on NEW)

```bash
sudo ./migrate.sh prepare
sudo ./migrate.sh copy
```

**Expected:** every step ends `done`; OLD is untouched and its apps still run. Try the resume
path on purpose: run `sudo ./migrate.sh copy` again and see every step `skip`.

Break something once to test resume: stop sshd on OLD for a minute during `copy` (or press
Ctrl-C), see the `FAILED at step` message, fix it, re-run the same command.

## 5. Cutover (on NEW)

Optional: in a second terminal on NEW run `sudo ./hopover watch` and tunnel
`ssh -L 8585:127.0.0.1:8585 root@NEW` to see live progress and OLD's containers stop.


```bash
sudo ./migrate.sh cutover
```

Type `yes` at both prompts. **Expected:** jobs disabled, containers stopped (web, worker, then db),
dump saved, final copy, services started in order, `verification passed`.

## 6. Check both sides

On OLD: `sudo ./rehearsal/check-old.sh > old-counts.env`. Copy `old-counts.env` to NEW.

On NEW:

```bash
sudo ./rehearsal/check-new.sh rehearsal-expected.env old-counts.env rehearsal-canaries.txt \
  report.json hopover-selection.json migrate.sh
```

Every line must be `PASS`. In particular: nothing was removed on OLD, the cron line is only
commented out, the SQLite and PostgreSQL rows written right up to the stop are present on NEW, the
locally built image is the exact one, NPM is the same version, port 81 is localhost only, and no
secret value appears in anything Hopover wrote.

## 7. Rollback test (on NEW), then redo

```bash
sudo ./migrate.sh rollback-old
```

On OLD: the containers run again and the cron line is back (`cat /etc/cron.d/rehearsal-backup`).
Then run `sudo ./migrate.sh cutover` again (new data written in between is copied again) and
re-run both checks.

## 8. Config review (on NEW; skip if you did not create the NPM host)

Pretend NEW has a new IP and a new domain:

```bash
printf 'admin@example.test\nTHE_PASSWORD_YOU_CHOSE\n' > /root/npm-login; chmod 600 /root/npm-login
./hopover review plan --report report.json --selection hopover-selection.json \
  --new-ipv4 NEW_IP --npm-url http://127.0.0.1:81 --npm-credentials-file /root/npm-login
./hopover review apply --plan hopover-changes.json     # answer y/n for each change
./hopover review undo  --plan hopover-changes.json
```

**Expected:** the proxy host's forward target `OLD_IP` is proposed as `NEW_IP`; the `.env` lines with
secrets are MANUAL. Open NPM and confirm the change really happened (this is the one place where
Hopover talks to a real Nginx Proxy Manager API: report any field or HTTP error verbatim).
Then `undo` and confirm it is back.

## 9. Enable jobs (on NEW)

```bash
sudo ./migrate.sh enable-jobs
sudo /usr/local/bin/rehearsal-backup.sh && ls -l /srv/backups
sudo ./rehearsal/check-new.sh ...    # same arguments; the cron line now reports as installed
```

## 10. Remove access and destroy

1. Delete the temporary key from OLD's `/root/.ssh/authorized_keys`, and `/root/hopover_key*` on NEW.
2. Destroy both VPSs at the provider. The rehearsal servers hold nothing real.

## Results

| Step | Pass? | Notes (exact message, time it took) |
|---|---|---|
| 2 scan: flags legacy-redis, no Canary in report | | |
| 4 prepare + copy; resume skips done steps | | |
| 5 cutover completes, verification passed | | |
| 6 check-old / check-new all PASS | | |
| 7 rollback-old restores OLD; cutover again works | | |
| 8 review plan/apply/undo against real NPM | | |
| 9 enable-jobs; backup runs | | |

Send me the failing step's output (`/var/log/hopover-migrate.log` holds no secret values; the
`/var/lib/hopover/logs/` files may contain data fragments, so look before you share them).
