package sysinfo

import (
	"strings"
	"testing"
)

func TestParseOSRelease(t *testing.T) {
	o := ParseOSRelease([]byte("PRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\nVERSION_ID=\"12\"\nVERSION_CODENAME=bookworm\nID=debian\n"))
	if o.ID != "debian" || o.Version != "12" || o.Codename != "bookworm" || !strings.HasPrefix(o.Pretty, "Debian") {
		t.Errorf("%+v", o)
	}
}

func TestParseIPAddr(t *testing.T) {
	in := `[{"ifname":"lo","addr_info":[{"family":"inet","local":"127.0.0.1","prefixlen":8,"scope":"host"}]},
{"ifname":"eth0","addr_info":[{"family":"inet","local":"198.51.100.7","prefixlen":24,"scope":"global"},
 {"family":"inet","local":"100.64.1.2","prefixlen":10,"scope":"global"},
 {"family":"inet6","local":"2001:db8::1","prefixlen":64,"scope":"global"},
 {"family":"inet6","local":"fd12::1","prefixlen":64,"scope":"global"},
 {"family":"inet6","local":"fe80::1","prefixlen":64,"scope":"link"}]},
{"ifname":"br-1234","addr_info":[{"family":"inet","local":"172.20.0.1","prefixlen":16,"scope":"global"}]},
{"ifname":"veth9","addr_info":[{"family":"inet6","local":"2001:db8::99","prefixlen":64,"scope":"global"}]}]`
	got, err := ParseIPAddr([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, a := range got {
		s = append(s, a.Family+" "+a.Address+" "+a.Kind)
	}
	want := "ipv4 100.64.1.2 cgnat|ipv4 198.51.100.7 public|ipv6 2001:db8::1 public|ipv6 fd12::1 private"
	if strings.Join(s, "|") != want {
		t.Errorf("got %v", s)
	}
	if _, err := ParseIPAddr([]byte("nonsense")); err == nil {
		t.Error("garbage accepted")
	}
}

func TestParseSS(t *testing.T) {
	in := `tcp LISTEN 0 4096 0.0.0.0:443 0.0.0.0:* users:(("docker-proxy",pid=1,fd=4))
tcp LISTEN 0 128 [::]:22 [::]:* users:(("sshd",pid=2,fd=4))
tcp LISTEN 0 128 127.0.0.1:5432 0.0.0.0:*
udp UNCONN 0 0 127.0.0.53%lo:53 0.0.0.0:* users:(("systemd-resolve",pid=3,fd=13))
tcp LISTEN 0 128 *:8080 *:*
garbage
`
	ps := ParseSS([]byte(in))
	if len(ps) != 5 {
		t.Fatalf("got %+v", ps)
	}
	by := map[int]string{}
	for _, p := range ps {
		by[p.Port] = p.Process
		if p.Port == 5432 && !p.Local || p.Port == 22 && (p.Local || p.Address != "::") || p.Port == 53 && (!p.Local || p.Address != "127.0.0.53") {
			t.Errorf("bad listener %+v", p)
		}
	}
	if by[443] != "docker-proxy" || by[22] != "sshd" || by[5432] != "" {
		t.Errorf("processes = %v", by)
	}
}

func TestParseDF(t *testing.T) {
	d := ParseDF([]byte("Filesystem Type 1-blocks Used Available Capacity Mounted on\n/dev/sda1 ext4 1000 400 600 40% /\n/dev/sdb1 xfs 2000 500 1500 25% /mnt/my disk\nbroken\n"))
	if len(d) != 2 || d[0].MountPoint != "/" || d[0].UsedBytes != 400 || d[0].FreeBytes != 600 || d[1].MountPoint != "/mnt/my disk" || d[1].TotalBytes != 2000 {
		t.Errorf("%+v", d)
	}
}
