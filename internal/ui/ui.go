// Package ui serves the selection page. It listens on a loopback address
// only; reach it from another machine through an SSH tunnel.
package ui

import (
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/aljaz-h/hopover/internal/selection"
)

//go:embed index.html
var page string

// Server holds the report index and the path the selection is saved to.
type Server struct {
	idx   *selection.Index
	out   string
	token string
	mu    sync.Mutex
	saved bool
}

// New creates a server. The selection is only ever written to out.
func New(idx *selection.Index, out string) (*Server, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return &Server{idx: idx, out: out, token: hex.EncodeToString(b)}, nil
}

// Listen opens addr and refuses anything that is not a loopback address.
func Listen(addr string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("bad --addr %q: %w", addr, err)
	}
	if host == "" {
		return nil, errors.New("--addr must name a loopback address such as 127.0.0.1:8484; the UI never listens on all interfaces")
	}
	ip := net.ParseIP(host)
	if ip == nil {
		if host != "localhost" {
			return nil, fmt.Errorf("--addr host %q is not allowed: use 127.0.0.1, [::1] or localhost", host)
		}
		ip = net.IPv4(127, 0, 0, 1)
		addr = net.JoinHostPort("127.0.0.1", mustPort(addr))
	}
	if !ip.IsLoopback() {
		return nil, fmt.Errorf("--addr %s is not a loopback address: the UI listens on localhost only (use an SSH tunnel)", addr)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	if ta, ok := ln.Addr().(*net.TCPAddr); !ok || !ta.IP.IsLoopback() {
		ln.Close()
		return nil, errors.New("listener is not on a loopback address")
	}
	return ln, nil
}

func mustPort(addr string) string { _, p, _ := net.SplitHostPort(addr); return p }

// Token is the secret the page must send with every POST.
func (s *Server) Token() string { return s.token }

// Saved reports whether a selection has been written.
func (s *Server) Saved() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.saved }

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.index)
	mux.HandleFunc("/api/state", s.state)
	mux.HandleFunc("/api/evaluate", s.evaluate)
	mux.HandleFunc("/api/save", s.save)
	return s.guard(mux)
}

// guard rejects requests whose Host or Origin is not local (DNS rebinding,
// cross-site requests) and sets restrictive headers.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !localHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			u, err := url.Parse(o)
			if err != nil || !localHost(u.Host) || u.Host != r.Host {
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
		}
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self' 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func localHost(hostport string) bool {
	h := hostport
	if hh, _, err := net.SplitHostPort(hostport); err == nil {
		h = hh
	}
	h = strings.Trim(h, "[]")
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	io.WriteString(w, strings.Replace(page, "{{TOKEN}}", s.token, 1))
}

type stateResp struct {
	Host      string           `json:"host"`
	Generated string           `json:"generated_at"`
	Partial   []string         `json:"partial"`
	Items     []selection.Item `json:"items"`
	Selected  []string         `json:"selected"`
	Out       string           `json:"out"`
	Result    selection.Result `json:"result"`
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	def := s.idx.Defaults()
	var partial []string
	for _, p := range s.idx.R.Scan.Partial {
		partial = append(partial, p.Section+": "+p.Reason)
	}
	writeJSON(w, stateResp{Host: s.idx.R.Host.Hostname, Generated: s.idx.R.GeneratedAt, Partial: partial,
		Items: s.idx.Items, Selected: def, Out: s.out, Result: s.idx.Evaluate(def)})
}

type selReq struct {
	Selected []string `json:"selected"`
}

func (s *Server) readSel(w http.ResponseWriter, r *http.Request) (selReq, bool) {
	var req selReq
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return req, false
	}
	if r.Header.Get("X-Hopover-Token") != s.token {
		http.Error(w, "bad token", http.StatusForbidden)
		return req, false
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		http.Error(w, "json only", http.StatusUnsupportedMediaType)
		return req, false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return req, false
	}
	return req, true
}

func (s *Server) evaluate(w http.ResponseWriter, r *http.Request) {
	req, ok := s.readSel(w, r)
	if !ok {
		return
	}
	writeJSON(w, s.idx.Evaluate(req.Selected))
}

func (s *Server) save(w http.ResponseWriter, r *http.Request) {
	req, ok := s.readSel(w, r)
	if !ok {
		return
	}
	res := s.idx.Evaluate(req.Selected)
	for _, wn := range res.Warnings {
		if wn.Severity == "error" {
			http.Error(w, "fix the errors first: "+wn.Message, http.StatusUnprocessableEntity)
			return
		}
	}
	if err := s.idx.Save(s.out, req.Selected); err != nil {
		http.Error(w, "cannot save: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.mu.Lock()
	s.saved = true
	s.mu.Unlock()
	writeJSON(w, map[string]any{"saved": s.out, "at": time.Now().UTC().Format(time.RFC3339), "result": res})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
