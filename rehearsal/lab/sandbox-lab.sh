#!/usr/bin/env bash
# Two "servers" on one Linux machine: separate root filesystems, PID, mount, UTS and network
# namespaces, a real systemd as init, and a private bridge between them. Internet access only
# through a forwarder to the machine's own HTTP(S) proxy (no NAT route).
#   lab.sh up NAME IP     lab.sh exec NAME cmd...     lab.sh down NAME     lab.sh status
set -uo pipefail
LAB=/var/lab; BR=hopbr0; NET=10.77.0
die() { echo "lab: $*" >&2; exit 1; }
[ "$(id -u)" = 0 ] || die "root only"
CG=/sys/fs/cgroup

bridge_up() {
  ip link show $BR >/dev/null 2>&1 || { ip link add $BR type bridge && ip addr add $NET.1/24 dev $BR && ip link set $BR up; }
  # forward the machine's proxy to the bridge address, so the servers use the same egress policy
  if ! ss -ltn | grep -q "$NET.1:45683"; then
    px="${HTTPS_PROXY:-}"; px="${px#http://}"
    nohup socat TCP-LISTEN:${px##*:},bind=$NET.1,fork,reuseaddr TCP:$px >/var/lab/socat.log 2>&1 &
    sleep 0.5
  fi
  mountpoint -q $CG/systemd 2>/dev/null || { mkdir -p $CG/systemd && mount -t cgroup -o none,name=systemd cgroup $CG/systemd; }
}

cmd_up() {
  name="$1"; ip4="$2"; root=$LAB/$name; [ -d "$root" ] || die "no root filesystem $root"
  [ ! -s $LAB/$name.pid ] || kill -0 "$(cat $LAB/$name.pid)" 2>/dev/null && [ -s $LAB/$name.pid ] && die "$name is running"
  bridge_up
  ip netns del $name 2>/dev/null; ip link del vh-$name 2>/dev/null
  ip netns add $name
  ip link add vh-$name type veth peer name vc-$name
  ip link set vh-$name master $BR up
  ip link set vc-$name netns $name
  ip -n $name link set lo up
  ip -n $name link set vc-$name name eth0
  ip -n $name addr add $ip4/24 dev eth0
  ip -n $name link set eth0 up
  ip -n $name route add default via $NET.1
  for c in $(ls $CG); do
    [ -d $CG/$c ] && [ ! -L $CG/$c ] || continue
    mkdir -p $CG/$c/lab-$name
    if [ "$c" = cpuset ]; then cat $CG/cpuset/cpuset.cpus >$CG/cpuset/lab-$name/cpuset.cpus; cat $CG/cpuset/cpuset.mems >$CG/cpuset/lab-$name/cpuset.mems; fi
  done
  cat >$root/usr/local/sbin/lab-init <<'INIT'
#!/bin/sh
exec /usr/bin/env container=lxc /sbin/init
INIT
  chmod 755 $root/usr/local/sbin/lab-init
  nohup ip netns exec $name bash -c '
    for c in $(ls '$CG'); do [ -d '$CG'/$c/lab-'$name' ] && echo $$ >'$CG'/$c/lab-'$name'/cgroup.procs; done
    exec unshare --mount --pid --uts --ipc --cgroup --fork bash -c "
      set -e
      mount --make-rprivate /
      mount --bind '$root' '$root'
      mount -t proc proc '$root'/proc
      mount -t sysfs sysfs '$root'/sys
      mount -t tmpfs -o mode=755 tmpfs '$root'/run
      mount -t tmpfs tmpfs '$root'/tmp
      mount --rbind /dev '$root'/dev
      hostname '$name'-lab
      cd '$root'; mkdir -p .oldroot; pivot_root . .oldroot; cd /; umount -l /.oldroot; rmdir /.oldroot 2>/dev/null || true
      exec /usr/local/sbin/lab-init"
  ' >$LAB/$name.log 2>&1 &
  sleep 3
  up="$(pgrep -f "unshare --mount --pid --uts --ipc --cgroup --fork" | head -n 50 | while read p; do ip netns identify $p 2>/dev/null | grep -qx $name && echo $p; done | head -1)"
  [ -n "$up" ] || { cat $LAB/$name.log; die "$name did not start"; }
  child="$(pgrep -P $up | head -1)"; echo "${child:-$up}" >$LAB/$name.pid
  echo "$name started (init pid $(cat $LAB/$name.pid), $ip4)"
}

cmd_exec() {
  name="$1"; shift; pid="$(cat $LAB/$name.pid 2>/dev/null)"; [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null || die "$name is not running"
  exec nsenter -t "$pid" -m -u -i -n -p -C -r -w/root -- /usr/bin/env -i HOME=/root TERM=dumb LANG=C.UTF-8 PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin "$@"
}

cmd_down() {
  name="$1"; pid="$(cat $LAB/$name.pid 2>/dev/null)"
  if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
    cmd_exec $name systemctl poweroff >/dev/null 2>&1 || true
    for _ in $(seq 1 30); do kill -0 "$pid" 2>/dev/null || break; sleep 1; done
    kill -KILL "$pid" 2>/dev/null || true
  fi
  rm -f $LAB/$name.pid
  ip netns del $name 2>/dev/null; ip link del vh-$name 2>/dev/null
  for c in $(ls $CG); do [ -d $CG/$c/lab-$name ] && { find $CG/$c/lab-$name -depth -type d -exec rmdir {} \; 2>/dev/null; }; done
  echo "$name stopped"
}

case "${1:-}" in
  up) cmd_up "$2" "$3" ;;
  exec) shift; cmd_exec "$@" ;;
  down) cmd_down "$2" ;;
  status) for n in old new; do [ -s $LAB/$n.pid ] && kill -0 "$(cat $LAB/$n.pid)" 2>/dev/null && echo "$n running" || echo "$n stopped"; done ;;
  *) sed -n '2,6p' "$0"; exit 1 ;;
esac
