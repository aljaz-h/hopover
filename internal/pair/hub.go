package pair

import (
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"time"
)

// Receipt describes the report that arrived over the link.
type Receipt struct {
	At    string `json:"at"`
	Path  string `json:"path,omitempty"`
	Bytes int    `json:"bytes"`
	OK    bool   `json:"ok"`
	Note  string `json:"note,omitempty"`
}

// PeerInfo is who is connected, as seen from this side.
type PeerInfo struct {
	Host     string `json:"host"`   // what the other side calls itself; not verified
	Remote   string `json:"remote"` // its address as seen here
	Since    string `json:"since"`
	LastSeen string `json:"last_seen"`
	AgeSec   int    `json:"age_sec"`
}

// Snapshot is what the page and the terminal show.
type Snapshot struct {
	State       string      `json:"state"` // off | waiting | paired | quiet
	Reason      string      `json:"reason,omitempty"`
	Addr        string      `json:"addr,omitempty"`
	Expires     string      `json:"expires,omitempty"`
	Fingerprint string      `json:"fingerprint,omitempty"`
	Peer        *PeerInfo   `json:"peer,omitempty"`
	Phase       string      `json:"phase,omitempty"`
	Error       string      `json:"error,omitempty"`
	Containers  []Container `json:"containers"`
	Report      *Receipt    `json:"report,omitempty"`
}

// Offer is returned once, when pairing starts. The code is never part of a Snapshot.
type Offer struct {
	Code        string    `json:"code"`
	Addr        string    `json:"addr"`
	Port        string    `json:"port"`
	Expires     time.Time `json:"expires"`
	Fingerprint string    `json:"fingerprint"`
}

// HubConfig configures the listening side.
type HubConfig struct {
	Addr       string                                     // where to listen when started, e.g. ":8686"
	Host       string                                     // this server's name, shown to the other side
	TTL        time.Duration                              // how long a code lives (default 10 minutes)
	MaxFail    int                                        // wrong proofs before the code dies (default 3)
	QuietAfter time.Duration                              // silence before the peer is called quiet (default 20 s)
	OnReport   func(b []byte, peer PeerInfo) (Ack, error) // stores a received report
	Logf       func(string, ...any)
}

// Hub is the listening side. It listens only between Start and Stop (or until the code dies with
// nobody paired).
type Hub struct {
	cfg HubConfig

	mu      sync.Mutex
	gen     int
	ln      net.Listener
	pin     []byte
	secret  []byte // nil once used or dead
	expires time.Time
	fails   int
	session []byte // resume key, memory only
	reason  string

	peer     *PeerInfo
	conn     *peerConn
	lastSeen time.Time
	status   Status
	report   *Receipt
	pending  chan struct{}
}

// peerConn serialises writes: the serving loop and Stop may both write.
type peerConn struct {
	net.Conn
	wmu sync.Mutex
}

func (p *peerConn) write(t byte, v any) error {
	p.wmu.Lock()
	defer p.wmu.Unlock()
	p.Conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return writeFrame(p.Conn, t, v)
}

func NewHub(cfg HubConfig) *Hub {
	if cfg.TTL == 0 {
		cfg.TTL = 10 * time.Minute
	}
	if cfg.MaxFail == 0 {
		cfg.MaxFail = 3
	}
	if cfg.QuietAfter == 0 {
		cfg.QuietAfter = 20 * time.Second
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	return &Hub{cfg: cfg, pending: make(chan struct{}, 8)}
}

// Start opens the port and returns a fresh one-time code. Any earlier pairing is ended.
func (h *Hub) Start() (Offer, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopLocked("replaced by a new code")
	cert, pin, err := newCert()
	if err != nil {
		return Offer{}, err
	}
	ln, err := net.Listen("tcp", h.cfg.Addr)
	if err != nil {
		return Offer{}, err
	}
	h.gen++
	gen := h.gen
	h.ln, h.pin, h.secret, h.fails, h.reason = ln, pin, randBytes(secretLen), 0, ""
	h.expires = time.Now().Add(h.cfg.TTL)
	h.status, h.report, h.session = Status{Containers: []Container{}}, nil, nil
	tl := tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13})
	go h.accept(tl, gen)
	time.AfterFunc(h.cfg.TTL, func() { h.expire(gen) })
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return Offer{Code: EncodeCode(h.secret, pin), Addr: ln.Addr().String(), Port: port, Expires: h.expires, Fingerprint: Fingerprint(pin)}, nil
}

// Stop closes the port and drops the connection.
func (h *Hub) Stop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopLocked("stopped")
}

func (h *Hub) stopLocked(why string) {
	if h.ln != nil {
		h.ln.Close()
		h.ln = nil
		h.reason = why
	}
	if h.conn != nil {
		h.conn.write(tBye, struct{}{}) // tell the old side this is on purpose, so it stops retrying
		h.conn.Close()
	}
	h.conn, h.peer = nil, nil
	h.secret, h.session = nil, nil
	h.gen++
}

func (h *Hub) expire(gen int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.gen == gen && h.secret != nil && h.peer == nil {
		h.stopLocked("the code expired unused")
	}
}

func (h *Hub) accept(ln net.Listener, gen int) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		select {
		case h.pending <- struct{}{}:
			go func() { defer func() { <-h.pending }(); h.handle(c, gen) }()
		default:
			c.Close() // too many half-open connections
		}
	}
}

func (h *Hub) handle(c net.Conn, gen int) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(15 * time.Second))
	tc, ok := c.(*tls.Conn)
	if !ok || tc.Handshake() != nil {
		return
	}
	exp, err := exporter(tc.ConnectionState())
	if err != nil {
		return
	}
	var hi hello
	if t, err := readFrame(c, serverFirst, &hi); err != nil || t != tHello || hi.V != 1 {
		return
	}
	var key []byte
	h.mu.Lock()
	if h.gen != gen {
		h.mu.Unlock()
		return
	}
	switch hi.Mode {
	case "pair":
		if h.secret == nil || time.Now().After(h.expires) {
			h.mu.Unlock()
			return
		}
		if !equal(hi.Proof, proof(h.secret, "client", exp)) {
			h.fails++
			if h.fails >= h.cfg.MaxFail {
				h.secret = nil
				h.cfg.Logf("pairing: code burned after %d wrong attempts", h.fails)
				if h.peer == nil {
					h.stopLocked("the code was burned after too many wrong attempts")
				}
			}
			h.mu.Unlock()
			return
		}
		key = h.secret
		h.secret = nil // one use
		h.session = randBytes(32)
	case "resume":
		if h.session == nil || !equal(hi.Proof, proof(h.session, "client", exp)) {
			h.mu.Unlock()
			return
		}
		key = h.session
	default:
		h.mu.Unlock()
		return
	}
	w := welcome{V: 1, Host: cleanText(h.cfg.Host, 64), Proof: proof(key, "server", exp)}
	if hi.Mode == "pair" {
		w.SessionKey = h.session
	}
	if err := writeFrame(c, tWelcome, w); err != nil {
		h.mu.Unlock()
		return
	}
	if h.conn != nil {
		h.conn.Close() // a reconnect replaces the old connection
	}
	remote, _, _ := net.SplitHostPort(c.RemoteAddr().String())
	now := time.Now()
	p := &PeerInfo{Host: cleanText(hi.Host, 64), Remote: remote, Since: now.UTC().Format(time.RFC3339)}
	pc := &peerConn{Conn: c}
	h.peer, h.conn, h.lastSeen = p, pc, now
	h.mu.Unlock()
	h.cfg.Logf("pairing: %s (%s) connected", p.Host, p.Remote)
	h.serve(pc, p)
}

func (h *Hub) serve(c *peerConn, p *PeerInfo) {
	send := c.write
	for {
		c.SetDeadline(time.Now().Add(45 * time.Second))
		var raw struct {
			Status
			Report []byte `json:"report"`
		}
		t, err := readFrame(c, serverAfter, &raw)
		if err != nil {
			h.drop(c)
			return
		}
		h.mu.Lock()
		stale := h.conn != c
		h.mu.Unlock()
		if stale {
			return
		}
		switch t {
		case tStatus:
			st := validStatus(raw.Status)
			h.mu.Lock()
			h.status, h.lastSeen = st, time.Now()
			h.mu.Unlock()
		case tPing:
			h.touch()
			if send(tPing, struct{}{}) != nil {
				h.drop(c)
				return
			}
		case tReport:
			h.touch()
			ack, rerr := Ack{OK: false, Note: "no report handler"}, error(nil)
			if h.cfg.OnReport != nil {
				ack, rerr = h.cfg.OnReport(raw.Report, *p)
				if rerr != nil {
					ack = Ack{OK: false, Note: cleanText(rerr.Error(), 300)}
				}
			}
			h.mu.Lock()
			h.report = &Receipt{At: time.Now().UTC().Format(time.RFC3339), Path: ack.Path, Bytes: len(raw.Report), OK: ack.OK, Note: ack.Note}
			h.mu.Unlock()
			if send(tAck, ack) != nil {
				h.drop(c)
				return
			}
		case tBye:
			h.drop(c)
			return
		}
	}
}

func (h *Hub) touch() { h.mu.Lock(); h.lastSeen = time.Now(); h.mu.Unlock() }

// drop forgets the connection but keeps the resume key: the other side may come back.
func (h *Hub) drop(c *peerConn) {
	h.mu.Lock()
	if h.conn == c {
		h.conn = nil
	}
	h.mu.Unlock()
	c.Close()
}

// Snapshot is safe to call at any time.
func (h *Hub) Snapshot() Snapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := Snapshot{State: "off", Reason: h.reason, Containers: []Container{}, Report: h.report}
	if h.ln == nil {
		return s
	}
	s.Addr, s.Fingerprint = h.ln.Addr().String(), Fingerprint(h.pin)
	if h.peer == nil || h.conn == nil && h.session == nil {
		s.State = "waiting"
		if h.secret == nil {
			s.State = "off"
		} else {
			s.Expires = h.expires.UTC().Format(time.RFC3339)
		}
		return s
	}
	age := time.Since(h.lastSeen)
	pi := *h.peer
	pi.LastSeen, pi.AgeSec = h.lastSeen.UTC().Format(time.RFC3339), int(age.Seconds())
	s.Peer, s.Phase, s.Error, s.Containers = &pi, h.status.Phase, h.status.Error, h.status.Containers
	s.State = "paired"
	if h.conn == nil || age > h.cfg.QuietAfter {
		s.State = "quiet"
	}
	return s
}

var ErrNotListening = errors.New("pairing is not open")
