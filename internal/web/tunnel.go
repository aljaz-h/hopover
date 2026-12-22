package web

import (
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"strings"
)

var (
	reUser = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	rePort = regexp.MustCompile(`^[0-9]{1,5}$`)
)

// tunnelTarget works out what the person typed to get here: the SSH user, this server's address
// and the SSH port. known wins over guesses. Anything it cannot tell stays an obvious <gap>.
func tunnelTarget(known string, getenv func(string) string, outbound func() string) (target, port string) {
	user := "<user>"
	for _, k := range []string{"SUDO_USER", "USER", "LOGNAME"} {
		if u := getenv(k); reUser.MatchString(u) {
			user = u
			break
		}
	}
	addr := ""
	// SSH_CONNECTION: client address, client port, server address, server port.
	if f := strings.Fields(getenv("SSH_CONNECTION")); len(f) == 4 {
		if ip := net.ParseIP(f[2]); ip != nil && !ip.IsLoopback() {
			addr = f[2]
		}
		if rePort.MatchString(f[3]) && f[3] != "22" {
			port = f[3]
		}
	}
	if net.ParseIP(known) != nil {
		addr = known
	}
	if addr == "" {
		addr = outbound()
	}
	if addr == "" {
		addr = "<this-server>"
	}
	return user + "@" + addr, port
}

// outboundIP is the address this machine uses to reach the internet. "Connecting" a UDP socket
// only looks up the route: nothing is sent.
func outboundIP() string {
	c, err := net.Dial("udp4", "192.0.2.1:9")
	if err != nil {
		return ""
	}
	defer c.Close()
	if a, ok := c.LocalAddr().(*net.UDPAddr); ok && !a.IP.IsLoopback() && !a.IP.IsUnspecified() {
		return a.IP.String()
	}
	return ""
}

// PrintTunnel explains how to reach the page from the person's own computer. known is this
// server's address when the person already gave it, or "".
func PrintTunnel(w io.Writer, port, known string) {
	target, sshPort := tunnelTarget(known, os.Getenv, outboundIP)
	p := ""
	if sshPort != "" {
		p = "-p " + sshPort + " "
	}
	fmt.Fprintf(w, `
Step 1. On YOUR OWN computer (not on this server), open a new terminal, run this and leave it open:

    ssh %s-L %s:127.0.0.1:%s %s

  Use the same address and key (-i FILE) you normally log in with, if they differ.

Step 2. Open the link below in the browser on your own computer.
`, p, port, port, target)
}

// PrintTunnelTrouble lists the errors people really hit, by the words they see.
func PrintTunnelTrouble(w io.Writer, port string) {
	fmt.Fprintf(w, `
If the page does not open:
  "refused to connect"              the terminal from step 1 is closed or not logged in: run it again.
  "Address already in use"          an older tunnel still uses port %s: close that terminal first.
  "UNPROTECTED PRIVATE KEY FILE"    (or "bad permissions", on Windows) copy the key into your own
                                    .ssh folder and make it private, in PowerShell:
                                      icacls "$HOME\.ssh\KEY" /inheritance:r /grant:r "$($env:USERNAME):R"

`, port)
}
