package watch

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aljaz-h/hopover/internal/pair"
)

func pairedServer(t *testing.T) (*Server, *pair.Hub, string) {
	t.Helper()
	d, _ := state(t)
	hub := pair.NewHub(pair.HubConfig{Addr: "127.0.0.1:0", Host: "newhost", QuietAfter: 150 * time.Millisecond,
		OnReport: func(b []byte, _ pair.PeerInfo) (pair.Ack, error) { return pair.Ack{OK: true, Path: "/tmp/r.json"}, nil }})
	t.Cleanup(hub.Stop)
	s, err := NewWith(d, Options{Pair: hub, PairHost: "203.0.113.9"})
	if err != nil {
		t.Fatal(err)
	}
	return s, hub, d
}

func TestPairingIsOffUnlessTurnedOn(t *testing.T) {
	_, s := state(t)
	c := login(t, s)
	if w := c.do("POST", "/api/pair/start", map[string]string{}); w.Code != 409 {
		t.Errorf("start without --pair: %d", w.Code)
	}
	var p Progress
	json.Unmarshal(c.do("GET", "/api/progress", nil).Body.Bytes(), &p)
	if p.Pair != nil {
		t.Error("the page must not claim pairing is available")
	}
}

func TestPairStartShowsTheCodeOnceAndNeedsCSRF(t *testing.T) {
	s, hub, _ := pairedServer(t)
	c := login(t, s)
	if w := c.do("POST", "/api/pair/start", map[string]string{}, true); w.Code != 403 {
		t.Errorf("start without the CSRF token: %d", w.Code)
	}
	if hub.Snapshot().State != "off" {
		t.Fatal("the port was opened without a valid request")
	}
	w := c.do("POST", "/api/pair/start", map[string]string{})
	var o struct {
		Code, Port, Fingerprint string
		JoinTo                  string `json:"join_to"`
	}
	json.Unmarshal(w.Body.Bytes(), &o)
	if w.Code != 200 || !strings.HasPrefix(o.Code, "HOP1-") || o.JoinTo != "203.0.113.9:"+o.Port {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for _, path := range []string{"/api/progress", "/api/session"} {
		if strings.Contains(c.do("GET", path, nil).Body.String(), o.Code) {
			t.Errorf("%s repeats the code", path)
		}
	}
	var p Progress
	json.Unmarshal(c.do("GET", "/api/progress", nil).Body.Bytes(), &p)
	if p.Pair == nil || p.Pair.State != "waiting" || p.Pair.Fingerprint != o.Fingerprint {
		t.Errorf("%+v", p.Pair)
	}
	if w := c.do("POST", "/api/pair/stop", map[string]string{}); w.Code != 200 || hub.Snapshot().State != "off" {
		t.Error("stop must close the port")
	}
	if w := c.do("GET", "/api/pair/start", nil); w.Code != 405 {
		t.Errorf("GET start: %d", w.Code)
	}
}

func TestPairedStatusReplacesTheSSHCheckAndQuietFallsBack(t *testing.T) {
	s, hub, _ := pairedServer(t)
	c := login(t, s)
	var o struct{ Code string }
	json.Unmarshal(c.do("POST", "/api/pair/start", map[string]string{}).Body.Bytes(), &o)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- pair.Agent(ctx, pair.AgentConfig{Addr: hubAddr(t, hub), Code: o.Code, Host: "oldhost", Interval: time.Hour,
			Collect: func(context.Context) pair.Status {
				return pair.Status{Containers: []pair.Container{{Name: "web-1", State: "running"}}}
			}})
	}()
	defer func() { cancel(); <-done }()
	get := func() Progress {
		var p Progress
		json.Unmarshal(c.do("GET", "/api/progress", nil).Body.Bytes(), &p)
		return p
	}
	var p Progress
	for i := 0; i < 300; i++ {
		if p = get(); p.Old.Source == "paired" && len(p.Old.Containers) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if p.Old.Source != "paired" || !p.Old.Reachable || p.Old.Containers[0].Name != "web-1" || p.Pair.Peer.Host != "oldhost" {
		t.Fatalf("paired status not used: %+v / %+v", p.Old, p.Pair)
	}
	time.Sleep(250 * time.Millisecond) // the agent only reports every hour: it goes quiet
	p = get()
	if p.Pair.State != "quiet" || p.Old.Source != "ssh" {
		t.Errorf("a silent old server must be shown as quiet, and the page must not keep showing stale paired data: %+v / %+v", p.Pair.State, p.Old.Source)
	}
}

func hubAddr(t *testing.T, h *pair.Hub) string {
	t.Helper()
	a := h.Snapshot().Addr
	if a == "" {
		t.Fatal("not listening")
	}
	return a
}
