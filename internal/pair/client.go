package pair

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// AgentConfig is the old server's side.
type AgentConfig struct {
	Addr   string // host:port of the new server
	Code   string
	Host   string // this server's name
	Report []byte // sent once after pairing, if not empty
	// Reports delivers a report produced after pairing (a scan that is still running); it is sent
	// when it arrives, and again after a reconnect only if the first send did not go through.
	Reports  <-chan []byte
	Collect  func(context.Context) Status
	Interval time.Duration // between status messages (default 5 s)
	Logf     func(string, ...any)
	// OnPaired is called once, with the new server's name and the certificate hash that was checked.
	OnPaired func(newHost, fingerprint string)
	// OnAck is called with the new server's answer to the report.
	OnAck func(Ack)
	// GiveUp is how long reconnecting may fail before the agent stops (default 10 minutes).
	GiveUp time.Duration
}

// ErrClosedByNew means the person closed pairing on the new server; the agent stops.
var ErrClosedByNew = errors.New("the new server closed pairing")

// ErrRejected means the new server no longer accepts this pairing: ask for a new code.
var ErrRejected = errors.New("the new server did not accept the code (wrong, already used, expired, or pairing was stopped there)")

type link struct {
	c   *tls.Conn
	wmu sync.Mutex
	key []byte
	srv string
}

func (l *link) send(t byte, v any) error {
	l.wmu.Lock()
	defer l.wmu.Unlock()
	l.c.SetWriteDeadline(time.Now().Add(30 * time.Second))
	return writeFrame(l.c, t, v)
}

func dial(ctx context.Context, cfg AgentConfig, mode string, key, pin []byte) (*link, error) {
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second}, Config: &tls.Config{
		InsecureSkipVerify:    true, // replaced by the pin below: the certificate has no name to check
		VerifyPeerCertificate: pinned(pin), MinVersion: tls.VersionTLS13}}
	nc, err := d.DialContext(ctx, "tcp", cfg.Addr)
	if err != nil {
		return nil, err
	}
	c := nc.(*tls.Conn)
	c.SetDeadline(time.Now().Add(15 * time.Second))
	exp, err := exporter(c.ConnectionState())
	if err != nil {
		c.Close()
		return nil, err
	}
	if err := writeFrame(c, tHello, hello{V: 1, Mode: mode, Host: cleanText(cfg.Host, 64), Proof: proof(key, "client", exp)}); err != nil {
		c.Close()
		return nil, err
	}
	var w welcome
	if _, err := readFrame(c, clientFirst, &w); err != nil {
		c.Close()
		if errors.Is(err, errFrame) {
			return nil, err
		}
		return nil, ErrRejected // the server closes without an answer when the proof is wrong
	}
	if !equal(w.Proof, proof(key, "server", exp)) {
		c.Close()
		return nil, errors.New("the other end did not prove it knows the code: not trusted, nothing was sent")
	}
	l := &link{c: c, key: key, srv: cleanText(w.Host, 64)}
	if mode == "pair" {
		if len(w.SessionKey) != 32 {
			c.Close()
			return nil, errFrame
		}
		l.key = w.SessionKey
	}
	return l, nil
}

// Agent pairs, sends the report once (if any), then reports status until ctx ends. It reconnects
// with the session key after a break, and returns ErrRejected if the new side forgot the pairing.
func Agent(ctx context.Context, cfg AgentConfig) error {
	if cfg.Interval == 0 {
		cfg.Interval = 5 * time.Second
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	giveUp := cfg.GiveUp
	if giveUp == 0 {
		giveUp = 10 * time.Minute
	}
	if len(cfg.Report) > MaxReportBytes*3/4 {
		return fmt.Errorf("the report is larger than %d MiB", MaxReportBytes*3/4>>20)
	}
	secret, pin, err := ParseCode(cfg.Code)
	if err != nil {
		return err
	}
	l, err := dial(ctx, cfg, "pair", secret, pin)
	if err != nil {
		return err
	}
	session := l.key
	if cfg.OnPaired != nil {
		cfg.OnPaired(l.srv, Fingerprint(pin))
	}
	st := &agentState{report: cfg.Report}
	backoff := time.Second
	for {
		err := cfg.run(ctx, l, st)
		l.c.Close()
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, ErrClosedByNew) {
			return ErrClosedByNew
		}
		cfg.Logf("link lost (%v); reconnecting", err)
		lost := time.Now()
		for {
			if time.Since(lost) > giveUp {
				return fmt.Errorf("could not reach the new server for %s; stopping (start `pair join` again with a new code if pairing is still wanted)", giveUp.Round(time.Second))
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(backoff):
			}
			l, err = dial(ctx, cfg, "resume", session, pin)
			if err == nil {
				backoff = time.Second
				break
			}
			if errors.Is(err, ErrRejected) || errors.Is(err, errPin) {
				return ErrRejected
			}
			backoff = min(backoff*2, 30*time.Second)
		}
	}
}

type agentState struct {
	report []byte // waiting to be sent
	phase  string
}

func (cfg AgentConfig) run(ctx context.Context, l *link, ag *agentState) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errc := make(chan error, 1)
	go func() { // the only thing read from the new server: answers and pings. Nothing is executed.
		for {
			l.c.SetReadDeadline(time.Now().Add(60 * time.Second))
			var a Ack
			t, err := readFrame(l.c, clientAfter, &a)
			if err != nil {
				errc <- err
				return
			}
			switch t {
			case tAck:
				if cfg.OnAck != nil {
					cfg.OnAck(a)
				}
			case tBye:
				errc <- ErrClosedByNew
				return
			}
		}
	}()
	tick := time.NewTicker(cfg.Interval)
	defer tick.Stop()
	for {
		st := Status{Containers: []Container{}}
		if cfg.Collect != nil {
			st = cfg.Collect(ctx)
		}
		if len(ag.report) > 0 {
			if err := l.send(tReport, struct {
				Report []byte `json:"report"`
			}{ag.report}); err != nil {
				return err
			}
			ag.report, ag.phase = nil, "report-sent"
		}
		if ag.phase != "" {
			st.Phase = ag.phase
		}
		if err := l.send(tStatus, st); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			l.send(tBye, struct{}{})
			return nil
		case err := <-errc:
			return err
		case b := <-cfg.Reports:
			if len(b) <= MaxReportBytes*3/4 {
				ag.report = b
			}
		case <-tick.C:
		}
	}
}
