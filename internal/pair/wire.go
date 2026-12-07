package pair

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

// Frame types. A frame is one type byte, a four byte length and a JSON body.
const (
	tHello   byte = 1
	tWelcome byte = 2
	tReport  byte = 3
	tStatus  byte = 4
	tAck     byte = 5
	tPing    byte = 6
	tBye     byte = 7
)

// MaxReportBytes is the largest report accepted over the link.
const MaxReportBytes = 16 << 20

var maxLen = map[byte]uint32{tHello: 4 << 10, tWelcome: 4 << 10, tReport: MaxReportBytes, tStatus: 64 << 10, tAck: 4 << 10, tPing: 256, tBye: 1 << 10}

// What each side is willing to read. Anything else closes the connection.
var (
	serverFirst = map[byte]bool{tHello: true}
	serverAfter = map[byte]bool{tReport: true, tStatus: true, tPing: true, tBye: true}
	clientFirst = map[byte]bool{tWelcome: true}
	clientAfter = map[byte]bool{tAck: true, tPing: true, tBye: true}
)

var errFrame = errors.New("unexpected message from the other side")

func writeFrame(w io.Writer, t byte, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if uint32(len(b)) > maxLen[t] {
		return fmt.Errorf("message too large (%d bytes)", len(b))
	}
	var buf bytes.Buffer
	buf.WriteByte(t)
	binary.Write(&buf, binary.BigEndian, uint32(len(b)))
	buf.Write(b)
	_, err = w.Write(buf.Bytes())
	return err
}

func readFrame(r io.Reader, allowed map[byte]bool, v any) (byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, err
	}
	t, n := h[0], binary.BigEndian.Uint32(h[1:])
	if !allowed[t] || n > maxLen[t] {
		return 0, errFrame
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return 0, err
	}
	if v != nil {
		if err := json.Unmarshal(body, v); err != nil {
			return 0, errFrame
		}
	}
	return t, nil
}

type hello struct {
	V     int    `json:"v"`
	Mode  string `json:"mode"` // pair | resume
	Host  string `json:"host"`
	Proof []byte `json:"proof"`
}

type welcome struct {
	V          int    `json:"v"`
	Host       string `json:"host"`
	Proof      []byte `json:"proof"`
	SessionKey []byte `json:"session_key,omitempty"`
}

// Ack answers a report.
type Ack struct {
	OK   bool   `json:"ok"`
	Note string `json:"note,omitempty"`
	Path string `json:"path,omitempty"`
}

// Container is one container as the old server reports it: a name and a state, nothing else.
type Container struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// Status is what the old server sends every few seconds.
type Status struct {
	Phase      string      `json:"phase,omitempty"` // scanning | idle | report-sent
	Error      string      `json:"error,omitempty"`
	Containers []Container `json:"containers"`
}

var reName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func cleanText(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if len(s) > n {
		s = s[:n]
	}
	return strings.ToValidUTF8(s, "")
}

// validStatus keeps only what the page may show.
func validStatus(s Status) Status {
	out := Status{Phase: "", Error: cleanText(s.Error, 200), Containers: []Container{}}
	switch s.Phase {
	case "scanning", "idle", "report-sent":
		out.Phase = s.Phase
	}
	for _, c := range s.Containers {
		if len(out.Containers) >= 300 {
			break
		}
		if reName.MatchString(c.Name) {
			out.Containers = append(out.Containers, Container{Name: c.Name, State: cleanText(c.State, 20)})
		}
	}
	return out
}

func exporter(cs tls.ConnectionState) ([]byte, error) {
	return cs.ExportKeyingMaterial("EXPORTER-hopover-pair-v1", nil, 32)
}

// proof binds a key to this TLS session and to a role, so a proof cannot be replayed on another
// connection or reflected back.
func proof(key []byte, role string, exp []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("hopover-pair-v1\x00" + role + "\x00"))
	m.Write(exp)
	return m.Sum(nil)
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}

func within(d time.Duration) time.Time { return time.Now().Add(d) }

func equal(a, b []byte) bool { return len(a) == len(b) && hmac.Equal(a, b) }
