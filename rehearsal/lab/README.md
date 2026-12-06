# Sandbox lab (what was used to rehearse without two VPSs)

`sandbox-lab.sh` runs two "servers" on one Linux machine: a separate Ubuntu 24.04 root
filesystem each (debootstrap), real systemd as init, their own PID, mount, UTS, IPC, cgroup and
network namespaces, a private bridge between them (10.77.0.0/24) and real sshd, Docker, cron,
rsync and PostgreSQL/SQLite. It needs root and is **not** for your own computer's daily use: it
changes the host's network (a bridge and veth pairs). The two-VM Multipass route in
`RUNBOOK.md` is the safer way to repeat this on your PC.

Internet access is only through the machine's own HTTPS proxy (forwarded to the bridge
address). There is no NAT route out. See `LAB-RESULTS.md` for what ran and what did not.

```
sudo ./sandbox-lab.sh up old 10.77.0.11
sudo ./sandbox-lab.sh up new 10.77.0.12
sudo ./sandbox-lab.sh exec old bash      # a shell inside OLD
sudo ./sandbox-lab.sh down old
```

Root filesystems are expected at `/var/lab/base` (copied to `/var/lab/old` and `/var/lab/new`).
