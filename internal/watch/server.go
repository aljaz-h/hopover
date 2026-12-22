package watch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/aljaz-h/hopover/internal/pair"
	"github.com/aljaz-h/hopover/internal/web"
)

// Options configure the optional parts of the page.
type Options struct {
	Auth   *web.Auth
	Review *Review // nil: the review screen explains how to turn it on
	// Lookup resolves a name for the opt-in DNS check; nil uses the system resolver.
	Lookup func(ctx context.Context, network, host string) ([]string, error)
	// Pair is the optional link to the old server; nil turns the pairing panel off.
	Pair *pair.Hub
	// PairHost is the address the old server should connect to (the new server's public IP), if known.
	PairHost string
}

// Server reads one state directory.
type Server struct {
	state    string
	auth     *web.Auth
	rev      *Review
	look     func(ctx context.Context, network, host string) ([]string, error)
	pair     *pair.Hub
	pairHost string

	mu      sync.Mutex
	oldAt   time.Time
	oldInfo OldServer

	apMu  sync.Mutex // one approval write at a time
	revMu sync.Mutex // one review action at a time
	dnsMu sync.Mutex
	dnsOn bool // the DNS check is off until the person turns it on
}

func New(state string) (*Server, error) { return NewWith(state, Options{}) }

func NewWith(state string, o Options) (*Server, error) {
	fi, err := os.Stat(state)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, os.ErrInvalid
	}
	if o.Auth == nil {
		o.Auth = web.NewAuth()
	}
	return &Server{state: state, auth: o.Auth, rev: o.Review, look: o.Lookup, pair: o.Pair, pairHost: o.PairHost}, nil
}

// Auth returns the access-link issuer (the command prints the links).
func (s *Server) Auth() *web.Auth { return s.auth }

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/assets/", web.Assets())
	mux.HandleFunc("/", s.index)
	mux.Handle("/api/session", s.auth.RequireSession(s.session))
	mux.Handle("/api/progress", s.auth.RequireSession(s.progress))
	mux.Handle("/api/approve", s.auth.RequireSession(s.approve))
	mux.Handle("/api/review", s.auth.RequireSession(s.reviewState))
	mux.Handle("/api/review/build", s.auth.RequireSession(s.reviewBuild))
	mux.Handle("/api/review/apply", s.auth.RequireSession(s.reviewApply))
	mux.Handle("/api/review/undo", s.auth.RequireSession(s.reviewUndo))
	mux.Handle("/api/pair/start", s.auth.RequireSession(s.pairStart))
	mux.Handle("/api/pair/stop", s.auth.RequireSession(s.pairStop))
	mux.Handle("/api/dns", s.auth.RequireSession(s.dnsState))
	mux.Handle("/api/dns/toggle", s.auth.RequireSession(s.dnsToggle))
	mux.Handle("/api/dns/check", s.auth.RequireSession(s.dnsCheck))
	return web.Secure(mux)
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if t := r.URL.Query().Get("t"); t != "" {
		c, ok := s.auth.Redeem(t)
		if !ok {
			web.GatePage(w, web.GateUsed)
			return
		}
		s.auth.SetCookie(w, r, c)
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	sess, had := s.auth.Lookup(r)
	if sess == nil {
		if had {
			web.GatePage(w, web.GateExpired)
		} else {
			web.GatePage(w, web.GateNeeded)
		}
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(web.RunShell())
}

func (s *Server) session(w http.ResponseWriter, r *http.Request, sess *web.Session) {
	web.JSON(w, http.StatusOK, map[string]string{"csrf": sess.CSRF})
}

func (s *Server) progress(w http.ResponseWriter, r *http.Request, _ *web.Session) {
	web.JSON(w, http.StatusOK, s.Progress())
}

// ---- cutover approval -----------------------------------------------------------

// The questions the page may answer, and the word that must be typed to answer each.
// Rollback and enable-jobs are terminal-only.
var approvalWords = map[string]string{"cutover": "cutover", "start": "start"}

var reHex32 = regexp.MustCompile(`^[0-9a-f]{32}$`)

type approvalReq struct {
	RunID string `json:"run_id"`
	ID    string `json:"id"`
	Nonce string `json:"nonce"`
	At    string `json:"at"`
}

// approvalRequest returns the script's open question, only if it belongs to the run that is
// alive right now.
func (s *Server) approvalRequest() (approvalReq, bool) {
	var req approvalReq
	if !s.running() {
		return req, false
	}
	b, err := tail(filepath.Join(s.state, "approval-request.json"), 2048)
	if err != nil || json.Unmarshal(b, &req) != nil {
		return req, false
	}
	rid, err := tail(filepath.Join(s.state, "run.id"), 64)
	if err != nil || strings.TrimSpace(string(rid)) != req.RunID {
		return req, false
	}
	if !reHex32.MatchString(req.RunID) || !reHex32.MatchString(req.Nonce) || approvalWords[req.ID] == "" {
		return req, false
	}
	return req, true
}

func (s *Server) approve(w http.ResponseWriter, r *http.Request, _ *web.Session) {
	if r.Method != http.MethodPost {
		web.JSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return
	}
	var in struct {
		RunID string `json:"run_id"`
		ID    string `json:"id"`
		Word  string `json:"word"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
		web.JSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request", "message": "could not read the request"})
		return
	}
	s.apMu.Lock()
	defer s.apMu.Unlock()
	req, ok := s.approvalRequest()
	switch {
	case !ok:
		web.JSON(w, http.StatusConflict, map[string]string{"error": "nothing_to_approve", "message": "The script is not waiting for an answer right now. It may have moved on, or it has stopped."})
		return
	case in.RunID != req.RunID:
		web.JSON(w, http.StatusConflict, map[string]string{"error": "other_run", "message": "That approval belongs to another run of the script. Look at the page again."})
		return
	case in.ID != req.ID:
		web.JSON(w, http.StatusConflict, map[string]string{"error": "other_question", "message": "The script is asking something else now. Look at the page again."})
		return
	case strings.TrimSpace(in.Word) != approvalWords[req.ID]:
		web.JSON(w, http.StatusBadRequest, map[string]string{"error": "wrong_word", "message": "The word does not match. Nothing was approved."})
		return
	}
	dir := filepath.Join(s.state, "approvals")
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		web.JSON(w, http.StatusConflict, map[string]string{"error": "no_approvals_dir", "message": "The script's approval folder is missing. Answer in the terminal instead."})
		return
	}
	name := filepath.Join(dir, req.RunID+"."+req.ID)
	if err := writeAtomic(name, []byte("approved "+req.RunID+" "+req.ID+" "+req.Nonce+"\n")); err != nil {
		web.JSON(w, http.StatusInternalServerError, map[string]string{"error": "write_failed", "message": "Could not record the approval. Answer in the terminal instead."})
		return
	}
	web.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

func writeAtomic(name string, b []byte) error {
	tmp := name + ".part"
	os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, name)
}

var errBusy = errors.New("busy")
