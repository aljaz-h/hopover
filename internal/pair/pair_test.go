package pair

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aljaz-h/hopover/internal/report"
)

func newTestHub(t *testing.T, mut func(*HubConfig)) (*Hub, Offer) {
	t.Helper()
	cfg := HubConfig{Addr: "127.0.0.1:0", Host: "newhost"}
	if mut != nil {
		mut(&cfg)
	}
	h := NewHub(cfg)
	o, err := h.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Stop)
	return h, o
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func runAgent(t *testing.T, cfg AgentConfig) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	if cfg.Interval == 0 {
		cfg.Interval = 20 * time.Millisecond
	}
	go func() { done <- Agent(ctx, cfg) }()
	return func() error { cancel(); return <-done }
}

var someContainers = func(context.Context) Status {
	return Status{Containers: []Container{{Name: "web-1", State: "running"}, {Name: "db-1", State: "exited"}}}
}

func TestCodeRoundTripTypoAndFormat(t *testing.T) {
	s, p := randBytes(secretLen), randBytes(pinLen)
	c := EncodeCode(s, p)
	if !strings.HasPrefix(c, "HOP1-") {
		t.Fatalf("code %q", c)
	}
	for _, v := range []string{c, strings.ToLower(c), strings.ReplaceAll(c, "-", " "), strings.ReplaceAll(c, "-", ""), "  " + c + "\n"} {
		gs, gp, err := ParseCode(v)
		if err != nil || !bytes.Equal(gs, s) || !bytes.Equal(gp, p) {
			t.Errorf("ParseCode(%q): %v", v, err)
		}
	}
	bad := []byte(c)
	i := 7 // inside the first group of letters (the last character only has padding bits)
	if bad[i] == 'A' {
		bad[i] = 'B'
	} else {
		bad[i] = 'A'
	}
	for _, v := range []string{string(bad), c[:len(c)-6], "", "hello", c + "AAAA"} {
		if _, _, err := ParseCode(v); err == nil {
			t.Errorf("%q must not parse", v)
		}
	}
}

func TestPairingSendsReportAndStatus(t *testing.T) {
	var got []byte
	var peer PeerInfo
	h, o := newTestHub(t, func(c *HubConfig) {
		c.OnReport = func(b []byte, p PeerInfo) (Ack, error) {
			got, peer = b, p
			return Ack{OK: true, Path: "/x/report.json"}, nil
		}
	})
	var paired, acked sync.WaitGroup
	paired.Add(1)
	acked.Add(1)
	var srv, fp string
	stop := runAgent(t, AgentConfig{Addr: o.Addr, Code: o.Code, Host: "oldhost", Report: []byte(`{"a":1}`), Collect: someContainers,
		OnPaired: func(h, f string) { srv, fp = h, f; paired.Done() }, OnAck: func(a Ack) {
			if a.OK {
				acked.Done()
			}
		}})
	defer stop()
	paired.Wait()
	acked.Wait()
	if srv != "newhost" || fp != o.Fingerprint {
		t.Errorf("agent saw %q %q, want newhost %q", srv, fp, o.Fingerprint)
	}
	if string(got) != `{"a":1}` || peer.Host != "oldhost" || peer.Remote != "127.0.0.1" {
		t.Errorf("report %q from %+v", got, peer)
	}
	eventually(t, "status", func() bool { return len(h.Snapshot().Containers) == 2 })
	s := h.Snapshot()
	if s.State != "paired" || s.Phase != "report-sent" || s.Report == nil || !s.Report.OK || s.Peer.Host != "oldhost" {
		t.Errorf("snapshot %+v", s)
	}
	if b, _ := json.Marshal(s); strings.Contains(string(b), o.Code) || strings.Contains(string(b), "HOP1") {
		t.Error("the code must never be part of what the page can read")
	}
}

func TestCodeWorksOnlyOnce(t *testing.T) {
	_, o := newTestHub(t, nil)
	first := make(chan struct{})
	stop := runAgent(t, AgentConfig{Addr: o.Addr, Code: o.Code, Host: "old", OnPaired: func(string, string) { close(first) }})
	<-first
	defer stop()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := Agent(ctx, AgentConfig{Addr: o.Addr, Code: o.Code, Host: "thief"})
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("a used code must be refused, got %v", err)
	}
}

func TestWrongCodeThreeTimesBurnsTheCode(t *testing.T) {
	h, o := newTestHub(t, nil)
	_, pin, _ := ParseCode(o.Code)
	wrong := EncodeCode(randBytes(secretLen), pin) // right certificate, wrong secret
	for i := 0; i < 3; i++ {
		if err := Agent(context.Background(), AgentConfig{Addr: o.Addr, Code: wrong, Host: "x"}); !errors.Is(err, ErrRejected) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	// the real code no longer works either
	if err := Agent(context.Background(), AgentConfig{Addr: o.Addr, Code: o.Code, Host: "x"}); err == nil {
		t.Fatal("the code must be dead after three wrong attempts")
	}
	eventually(t, "port closed", func() bool { return h.Snapshot().State == "off" })
	if !strings.Contains(h.Snapshot().Reason, "wrong attempts") {
		t.Errorf("reason %q", h.Snapshot().Reason)
	}
	if c, err := net.DialTimeout("tcp", o.Addr, 300*time.Millisecond); err == nil {
		c.Close()
		t.Error("the port must be closed once the code is dead and nobody is paired")
	}
}

func TestWrongCertificateSendsNothing(t *testing.T) {
	_, o := newTestHub(t, nil) // the code is for this hub
	cert, _, err := newCert()  // a different server answers
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	read := make(chan int, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			read <- -1
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 4096)
		n, _ := c.Read(buf) // the handshake fails on the client side, so no application data arrives
		read <- n
	}()
	err = Agent(context.Background(), AgentConfig{Addr: ln.Addr().String(), Code: o.Code, Host: "old", Report: []byte("{}")})
	if err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("want a certificate mismatch, got %v", err)
	}
	if n := <-read; n > 0 {
		t.Errorf("%d bytes reached a server whose certificate did not match the code", n)
	}
}

// A proof recorded on one connection is useless on another: it is tied to the TLS session.
func TestRecordedProofCannotBeReplayed(t *testing.T) {
	h, o := newTestHub(t, nil)
	secret, pin, _ := ParseCode(o.Code)
	connect := func() (*tls.Conn, []byte) {
		c, err := tls.Dial("tcp", o.Addr, &tls.Config{InsecureSkipVerify: true, VerifyPeerCertificate: pinned(pin), MinVersion: tls.VersionTLS13})
		if err != nil {
			t.Fatal(err)
		}
		e, _ := exporter(c.ConnectionState())
		return c, e
	}
	c1, e1 := connect()
	recorded := proof(secret, "client", e1) // an eavesdropper cannot make this, but suppose it was recorded
	c1.Close()
	c2, _ := connect()
	defer c2.Close()
	writeFrame(c2, tHello, hello{V: 1, Mode: "pair", Host: "attacker", Proof: recorded})
	c2.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := readFrame(c2, clientFirst, &welcome{}); err == nil {
		t.Fatal("a replayed proof was accepted")
	}
	if h.Snapshot().State == "paired" {
		t.Fatal("paired by a replay")
	}
	// and the real owner of the code still gets in
	ok := make(chan struct{})
	stop := runAgent(t, AgentConfig{Addr: o.Addr, Code: o.Code, Host: "old", OnPaired: func(string, string) { close(ok) }})
	defer stop()
	<-ok
}

func TestCodeExpires(t *testing.T) {
	h, o := newTestHub(t, func(c *HubConfig) { c.TTL = 80 * time.Millisecond })
	eventually(t, "expiry", func() bool { return h.Snapshot().State == "off" })
	if !strings.Contains(h.Snapshot().Reason, "expired") {
		t.Errorf("reason %q", h.Snapshot().Reason)
	}
	if err := Agent(context.Background(), AgentConfig{Addr: o.Addr, Code: o.Code, Host: "x"}); err == nil {
		t.Error("an expired code must not pair")
	}
}

func TestResumeAfterABreakAndClosedForGoodAfterStop(t *testing.T) {
	h, o := newTestHub(t, nil)
	paired := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- Agent(context.Background(), AgentConfig{Addr: o.Addr, Code: o.Code, Host: "old", Collect: someContainers, Interval: 20 * time.Millisecond,
			OnPaired: func(string, string) { paired <- struct{}{} }})
	}()
	<-paired
	eventually(t, "paired", func() bool { return h.Snapshot().State == "paired" })
	h.mu.Lock()
	h.conn.Close() // the network breaks
	h.mu.Unlock()
	eventually(t, "quiet", func() bool { return h.Snapshot().State == "quiet" })
	eventually(t, "resumed", func() bool { return h.Snapshot().State == "paired" })
	h.Stop()
	if h.Snapshot().State != "off" {
		t.Fatal("stop must close the port")
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrClosedByNew) {
			t.Errorf("closing pairing on the new side must end the old side's agent for good, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the agent did not stop after the new side closed pairing")
	}
}

func TestSilentPeerIsReportedQuiet(t *testing.T) {
	h, o := newTestHub(t, func(c *HubConfig) { c.QuietAfter = 60 * time.Millisecond })
	stop := runAgent(t, AgentConfig{Addr: o.Addr, Code: o.Code, Host: "old", Collect: someContainers, Interval: time.Hour})
	defer stop()
	eventually(t, "paired", func() bool { return h.Snapshot().State == "paired" })
	eventually(t, "quiet", func() bool { return h.Snapshot().State == "quiet" })
	if h.Snapshot().Peer.AgeSec < 0 {
		t.Error("age")
	}
}

func authed(t *testing.T, o Offer) *tls.Conn {
	t.Helper()
	secret, pin, _ := ParseCode(o.Code)
	l, err := dial(context.Background(), AgentConfig{Addr: o.Addr, Host: "old"}, "pair", secret, pin)
	if err != nil {
		t.Fatal(err)
	}
	return l.c
}

func closed(c *tls.Conn) bool {
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, err := c.Read(make([]byte, 1))
	var ne net.Error
	return err != nil && !(errors.As(err, &ne) && ne.Timeout())
}

func TestUnknownAndOversizedMessagesCloseTheLink(t *testing.T) {
	_, o := newTestHub(t, nil)
	c := authed(t, o)
	c.Write([]byte{99, 0, 0, 0, 2, '{', '}'})
	if !closed(c) {
		t.Error("an unknown message type must close the connection")
	}
	_, o2 := newTestHub(t, nil)
	c = authed(t, o2)
	c.Write([]byte{tStatus, 0, 1, 0, 1}) // claims 64 KiB + 1
	if !closed(c) {
		t.Error("an oversized message must close the connection")
	}
	_, o3 := newTestHub(t, nil)
	c = authed(t, o3)
	c.Write([]byte{tWelcome, 0, 0, 0, 2, '{', '}'}) // a client may not send server messages
	if !closed(c) {
		t.Error("a server-only message from the client must close the connection")
	}
}

func TestFirstMessageMustBeHello(t *testing.T) {
	_, o := newTestHub(t, nil)
	_, pin, _ := ParseCode(o.Code)
	c, err := tls.Dial("tcp", o.Addr, &tls.Config{InsecureSkipVerify: true, VerifyPeerCertificate: pinned(pin), MinVersion: tls.VersionTLS13})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte{tReport, 0, 0, 0, 2, '{', '}'})
	if !closed(c) {
		t.Error("a report before authentication must be refused")
	}
}

func TestOldServerNeverReadsCommands(t *testing.T) {
	// The only types the old side reads after pairing are acknowledgements, pings and goodbye.
	for _, typ := range []byte{tHello, tWelcome, tReport, tStatus} {
		if clientAfter[typ] {
			t.Errorf("the old side would read message type %d", typ)
		}
	}
	var b bytes.Buffer
	writeFrame(&b, tReport, struct{ Report []byte }{[]byte("run rm -rf")})
	if _, err := readFrame(&b, clientAfter, nil); err == nil {
		t.Error("a report frame sent to the old side must be rejected")
	}
}

func TestStatusIsCleanedBeforeItIsShown(t *testing.T) {
	st := validStatus(Status{Phase: "<script>", Error: "a\x00b\n" + strings.Repeat("x", 500), Containers: []Container{
		{Name: "ok-1", State: "running\x1b[31m"}, {Name: "../bad", State: "x"}, {Name: "<img>", State: "x"}}})
	if st.Phase != "" || len(st.Containers) != 1 || st.Containers[0].Name != "ok-1" || strings.ContainsAny(st.Containers[0].State, "\x1b") || len(st.Error) > 200 || strings.ContainsAny(st.Error, "\x00\n") {
		t.Errorf("%+v", st)
	}
}

func TestStoreReport(t *testing.T) {
	dir := t.TempDir()
	good, _ := json.Marshal(report.Report{SchemaVersion: report.SchemaVersion, GeneratedAt: "2026-01-01T00:00:00Z"})
	dest := filepath.Join(dir, "hopover-report.json")
	a, err := StoreReport(dest, good)
	if err != nil || !a.OK || a.Path != dest {
		t.Fatalf("%+v %v", a, err)
	}
	if fi, _ := os.Stat(dest); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	other, _ := json.Marshal(report.Report{SchemaVersion: report.SchemaVersion, GeneratedAt: "2026-02-02T00:00:00Z"})
	a, err = StoreReport(dest, other)
	if err != nil || a.Path == dest || !strings.Contains(a.Path, ".received-") {
		t.Fatalf("an existing report must never be replaced: %+v %v", a, err)
	}
	if b, _ := os.ReadFile(dest); !bytes.Equal(b, good) {
		t.Error("the existing report was changed")
	}
	for _, bad := range [][]byte{nil, []byte("not json"), []byte(`{"schema_version":99}`), bytes.Repeat([]byte("a"), MaxReportBytes+1)} {
		if _, err := StoreReport(filepath.Join(dir, "x.json"), bad); err == nil {
			t.Errorf("%.20q accepted", bad)
		}
	}
	left, _ := filepath.Glob(filepath.Join(dir, ".hopover-received-*"))
	if len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

func TestAgentGivesUpWhenTheNewServerStaysUnreachable(t *testing.T) {
	h, o := newTestHub(t, nil)
	paired := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- Agent(context.Background(), AgentConfig{Addr: o.Addr, Code: o.Code, Host: "old", Interval: 20 * time.Millisecond, GiveUp: 400 * time.Millisecond,
			OnPaired: func(string, string) { paired <- struct{}{} }})
	}()
	<-paired
	eventually(t, "paired", func() bool { return h.Snapshot().State == "paired" })
	h.mu.Lock() // the machine vanishes: no goodbye, nothing listening
	h.ln.Close()
	h.conn.Conn.Close()
	h.mu.Unlock()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "could not reach the new server") {
			t.Errorf("got %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the agent keeps retrying forever")
	}
}
