package web

import (
	"bytes"
	"strings"
	"testing"
)

func TestTunnelTarget(t *testing.T) {
	out := func() string { return "10.0.0.5" }
	for _, c := range []struct {
		name, known  string
		env          map[string]string
		target, port string
	}{
		{"ssh session", "", map[string]string{"USER": "ubuntu", "SSH_CONNECTION": "1.2.3.4 555 203.0.113.9 22"}, "ubuntu@203.0.113.9", ""},
		{"sudo keeps the real user", "", map[string]string{"SUDO_USER": "ubuntu", "USER": "root"}, "ubuntu@10.0.0.5", ""},
		{"known address and other port", "198.51.100.7", map[string]string{"USER": "root", "SSH_CONNECTION": "1.2.3.4 555 10.1.1.1 2222"}, "root@198.51.100.7", "2222"},
		{"hostile environment", "x;reboot", map[string]string{"USER": "$(id)", "SSH_CONNECTION": "a b c;d 22;x"}, "<user>@10.0.0.5", ""},
	} {
		target, port := tunnelTarget(c.known, func(k string) string { return c.env[k] }, out)
		if target != c.target || port != c.port {
			t.Errorf("%s: %s %q", c.name, target, port)
		}
	}
	if got, _ := tunnelTarget("", func(string) string { return "" }, func() string { return "" }); got != "<user>@<this-server>" {
		t.Error(got)
	}
	var b bytes.Buffer
	PrintTunnel(&b, "8484", "198.51.100.7")
	PrintTunnelTrouble(&b, "8484")
	for _, s := range []string{"-L 8484:127.0.0.1:8484 ", "@198.51.100.7", "refused to connect", "icacls"} {
		if !strings.Contains(b.String(), s) {
			t.Errorf("missing %q in:\n%s", s, b.String())
		}
	}
}
