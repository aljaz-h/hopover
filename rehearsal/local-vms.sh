#!/usr/bin/env bash
# Runs the rehearsal on two free virtual machines on YOUR OWN computer, using Multipass
# (https://multipass.run; Windows, macOS on Intel, Linux). Run this on your computer, not on a server.
#
#   ./local-vms.sh up        create two Ubuntu 24.04 VMs: hop-old and hop-new
#   ./local-vms.sh push      copy ./hopover and ./rehearsal into both
#   ./local-vms.sh ips       show their addresses (use hop-old's as OLD_IP)
#   ./local-vms.sh shell old|new
#   ./local-vms.sh down      DELETE both VMs and everything in them (asks first)
#
# Hopover is x86-64 only. On a computer with an ARM chip (Apple Silicon, ARM Windows) the VMs
# are ARM and the script refuses to start: use cheap hourly VPSs instead (see RUNBOOK.md).
set -uo pipefail
OLD=hop-old; NEW=hop-new
die() { echo "ERROR: $*" >&2; exit 1; }
command -v multipass >/dev/null 2>&1 || die "multipass is not installed: https://multipass.run/install"

case "${1:-}" in
  up)
    case "$(uname -m)" in x86_64|amd64) ;; *) die "this computer is $(uname -m): the VMs would not be x86-64, which Hopover requires" ;; esac
    for n in "$OLD" "$NEW"; do
      multipass info "$n" >/dev/null 2>&1 && { echo "$n already exists"; continue; }
      multipass launch 24.04 --name "$n" --cpus 2 --memory 2G --disk 15G || die "could not create $n"
    done
    echo "Both VMs are up. Next: ./local-vms.sh push" ;;
  push)
    [ -x ./hopover ] || die "build the Linux binary first: GOOS=linux GOARCH=amd64 go build -o hopover ./cmd/hopover"
    [ -d ./rehearsal ] || die "run this from the repository root"
    file ./hopover 2>/dev/null | grep -q 'ELF 64-bit.*x86-64' || die "./hopover is not a Linux x86-64 binary (GOOS=linux GOARCH=amd64 go build -o hopover ./cmd/hopover)"
    for n in "$OLD" "$NEW"; do
      tar czf - hopover rehearsal | multipass exec "$n" -- tar xzf - -C /home/ubuntu || die "copy to $n failed"
      echo "copied to $n:/home/ubuntu"
    done
    echo "On each VM use: ./local-vms.sh shell old   (or new), then follow RUNBOOK.md with sudo." ;;
  ips)
    for n in "$OLD" "$NEW"; do printf '%s  ' "$n"; multipass info "$n" | awk '/IPv4/{print $2; exit}'; done
    echo "hop-new must reach hop-old on port 22; OLD_IP in the runbook is hop-old's address above (the page shows a REPLACE_ placeholder because a VM has no public IP: type this one)." ;;
  shell)
    case "${2:-}" in old) multipass shell "$OLD" ;; new) multipass shell "$NEW" ;; *) die "usage: $0 shell old|new" ;; esac ;;
  down)
    printf 'This DELETES %s and %s and everything in them. Type "delete" to continue: ' "$OLD" "$NEW"
    read -r a; [ "$a" = delete ] || die "not deleted"
    multipass delete --purge "$OLD" "$NEW" ;;
  *) sed -n '2,15p' "$0"; exit 1 ;;
esac
