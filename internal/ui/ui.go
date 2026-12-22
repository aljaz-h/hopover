// Package ui serves the selection page (screen 1). It listens on a loopback
// address only; reach it from another machine through an SSH tunnel.
//
// Everything that changes anything is a POST with the session's CSRF token:
// saving the selection file and, on request, a new read-only scan. Nothing
// here generates or runs a migration.
package ui

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/aljaz-h/hopover/internal/redact"
	"github.com/aljaz-h/hopover/internal/report"
	"github.com/aljaz-h/hopover/internal/selection"
	"github.com/aljaz-h/hopover/internal/web"
)

// ScanFunc runs one fixed read-only scan of this server.
type ScanFunc func(ctx context.Context) (*report.Report, error)

// Options configure the server.
type Options struct {
	ReportPath string // where the report is read from and rewritten after a scan
	Out        string // selection file
	Auth       *web.Auth
	// Scan is called by "Scan again". Nil disables it.
	Scan ScanFunc
	// ScanOff says why Scan is nil, when it is not because of --no-scan.
	ScanOff string
	// Sudo puts sudo in front of the next command: the files are root's when this runs under sudo.
	Sudo bool
	// Hostname returns this machine's name; "Scan again" is only offered when
	// it equals the report's host name. Defaults to os.Hostname.
	Hostname func() string
	// Fingerprint returns this server's SSH host key fingerprint (SHA256:...)
	// for the next-step command. Defaults to reading the ed25519 host key.
	Fingerprint func() (string, bool)
	Now         func() time.Time
	ScanTimeout time.Duration
}

type savedInfo struct {
	At         time.Time
	ReportTime string
}

type goneItem struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Group string `json:"group"`
}

// Server is the selection app.
type Server struct {
	o    Options
	auth *web.Auth

	mu         sync.Mutex
	idx        *selection.Index
	selected   []string
	known      map[string]bool
	gone       []goneItem
	saved      *savedInfo
	restored   string // report time of an older selection file that was loaded
	scanState  string // idle | running | failed
	scanErr    string
	scanStart  time.Time
	scanEnd    time.Time
	scanReason string // why scanning is not offered
	rootCtx    context.Context
	cancel     context.CancelFunc
}

// New creates a server around a loaded report.
func New(idx *selection.Index, o Options) (*Server, error) {
	if o.Auth == nil {
		o.Auth = web.NewAuth()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Hostname == nil {
		o.Hostname = func() string { h, _ := os.Hostname(); return h }
	}
	if o.Fingerprint == nil {
		o.Fingerprint = hostKeyFingerprint
	}
	if o.ScanTimeout == 0 {
		o.ScanTimeout = 15 * time.Minute
	}
	var err error
	if o.ReportPath, err = filepath.Abs(o.ReportPath); err != nil {
		return nil, err
	}
	if o.Out, err = filepath.Abs(o.Out); err != nil {
		return nil, err
	}
	s := &Server{o: o, auth: o.Auth, idx: idx, scanState: "idle", known: map[string]bool{}}
	s.rootCtx, s.cancel = context.WithCancel(context.Background())
	s.scanReason = s.scanDisabled()

	// Start from an earlier selection when there is one, matched by id.
	sel, known := idx.Defaults(), allIDs(idx)
	if f, err := selection.LoadSelection(o.Out); err == nil {
		sel = f.Selected
		known = f.Known
		if known == nil {
			known = allIDs(idx)
		}
		sel, _ = idx.Reconcile(sel, known)
		if f.ReportTime == idx.R.GeneratedAt {
			if fi, err := os.Stat(o.Out); err == nil {
				s.saved = &savedInfo{At: fi.ModTime(), ReportTime: f.ReportTime}
			}
		} else {
			s.restored = f.ReportTime
		}
	}
	s.selected = sel
	for _, id := range known {
		s.known[id] = true
	}
	return s, nil
}

func allIDs(idx *selection.Index) []string {
	out := make([]string, 0, len(idx.Items))
	for _, it := range idx.Items {
		out = append(out, it.ID)
	}
	return out
}

// Close cancels a running scan.
func (s *Server) Close() { s.cancel() }

// Auth returns the access-link issuer.
func (s *Server) Auth() *web.Auth { return s.auth }

// Saved reports whether a selection was written for the current report.
func (s *Server) Saved() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saved != nil && s.saved.ReportTime == s.idx.R.GeneratedAt
}

func (s *Server) scanDisabled() string {
	r := s.idx.R
	switch {
	case s.o.Scan == nil && s.o.ScanOff != "":
		return s.o.ScanOff
	case s.o.Scan == nil:
		return "Scanning from this page is turned off (started with --no-scan)."
	case !r.Scan.Live || r.Scan.Root != "/":
		return "This report was not a live scan of a server, so it cannot be repeated from here."
	case r.Host.Hostname != s.o.Hostname():
		return fmt.Sprintf("This report describes %q but Hopover is running on %q. Run the scan on %q instead.", r.Host.Hostname, s.o.Hostname(), r.Host.Hostname)
	}
	return ""
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/assets/", web.Assets())
	mux.HandleFunc("/", s.index)
	mux.Handle("/api/session", s.auth.RequireSession(s.session))
	mux.Handle("/api/state", s.auth.RequireSession(s.state))
	mux.Handle("/api/evaluate", s.auth.RequireSession(s.evaluate))
	mux.Handle("/api/save", s.auth.RequireSession(s.save))
	mux.Handle("/api/scan", s.auth.RequireSession(s.scan))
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
	w.Write(web.Shell())
}

func (s *Server) session(w http.ResponseWriter, r *http.Request, sess *web.Session) {
	web.JSON(w, http.StatusOK, map[string]string{"csrf": sess.CSRF})
}

// ---- state ------------------------------------------------------------------

type itemOut struct {
	selection.Item
	New bool `json:"new,omitempty"`
}

type addrOut struct {
	Address string `json:"address"`
	Family  string `json:"family"`
	Kind    string `json:"kind"`
}

type reportOut struct {
	Hostname    string    `json:"hostname"`
	OS          string    `json:"os"`
	Addresses   []addrOut `json:"addresses"`
	GeneratedAt string    `json:"generated_at"`
	ToolVersion string    `json:"tool_version"`
	Docker      bool      `json:"docker"`
	Live        bool      `json:"live"`
	Path        string    `json:"path"`
}

type savedOut struct {
	Path        string   `json:"path"`
	At          string   `json:"at"`
	ForThisScan bool     `json:"for_this_scan"`
	Command     string   `json:"command,omitempty"`
	Placeholder []string `json:"placeholders,omitempty"`
}

type scanOut struct {
	State          string `json:"state"` // idle | running | failed
	Enabled        bool   `json:"enabled"`
	DisabledReason string `json:"disabled_reason,omitempty"`
	Error          string `json:"error,omitempty"`
	StartedAt      string `json:"started_at,omitempty"`
	FinishedAt     string `json:"finished_at,omitempty"`
}

type stateOut struct {
	Report    reportOut          `json:"report"`
	Partial   []report.Partial   `json:"partial"`
	Attention []report.Attention `json:"attention"`
	Items     []itemOut          `json:"items"`
	Selected  []string           `json:"selected"`
	Result    selection.Result   `json:"result"`
	Gone      []goneItem         `json:"gone"`
	Saved     *savedOut          `json:"saved"`
	Restored  string             `json:"restored_from,omitempty"`
	Scan      scanOut            `json:"scan"`
	Out       string             `json:"out"`
	Totals    map[string]int     `json:"counts"`
}

func (s *Server) snapshot() stateOut {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.idx.R
	ro := reportOut{Hostname: r.Host.Hostname, OS: r.Host.OS.Pretty, GeneratedAt: r.GeneratedAt, ToolVersion: r.ToolVersion,
		Docker: r.Host.Docker.Available, Live: r.Scan.Live, Path: s.o.ReportPath}
	for _, a := range r.Host.Addresses {
		ro.Addresses = append(ro.Addresses, addrOut{a.Address, a.Family, a.Kind})
	}
	items := make([]itemOut, 0, len(s.idx.Items))
	counts := map[string]int{}
	for _, it := range s.idx.Items {
		items = append(items, itemOut{Item: it, New: !s.known[it.ID]})
		counts[it.Group]++
	}
	partial := r.Scan.Partial
	if partial == nil {
		partial = []report.Partial{}
	}
	att := r.Attention
	if att == nil {
		att = []report.Attention{}
	}
	gone := s.gone
	if gone == nil {
		gone = []goneItem{}
	}
	st := stateOut{Report: ro, Partial: partial, Attention: att, Items: items, Selected: append([]string{}, s.selected...),
		Result: s.idx.Evaluate(s.selected), Gone: gone, Restored: s.restored, Out: s.o.Out, Totals: counts}
	if s.saved != nil {
		so := &savedOut{Path: s.o.Out, At: s.saved.At.UTC().Format(time.RFC3339), ForThisScan: s.saved.ReportTime == r.GeneratedAt}
		if so.ForThisScan {
			so.Command, so.Placeholder = s.nextCommand()
		}
		st.Saved = so
	}
	st.Scan = scanOut{State: s.scanState, Enabled: s.scanReason == "", DisabledReason: s.scanReason, Error: s.scanErr}
	if !s.scanStart.IsZero() {
		st.Scan.StartedAt = s.scanStart.UTC().Format(time.RFC3339)
	}
	if !s.scanEnd.IsZero() {
		st.Scan.FinishedAt = s.scanEnd.UTC().Format(time.RFC3339)
	}
	return st
}

func (s *Server) state(w http.ResponseWriter, r *http.Request, _ *web.Session) {
	if r.Method != http.MethodGet {
		web.JSON(w, 405, map[string]string{"error": "method_not_allowed"})
		return
	}
	web.JSON(w, 200, s.snapshot())
}

type selReq struct {
	Selected []string `json:"selected"`
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		web.JSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "json_only"})
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	if err := dec.Decode(v); err != nil {
		web.JSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request"})
		return false
	}
	return true
}

func (s *Server) needPost(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		web.JSON(w, 405, map[string]string{"error": "method_not_allowed"})
		return false
	}
	return true
}

// remember keeps the browser's current choice so a reload or rescan starts
// from it. Unknown ids are dropped.
func (s *Server) remember(sel []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, id := range sel {
		if s.idx.Has(id) && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	s.selected = out
	return out
}

func (s *Server) evaluate(w http.ResponseWriter, r *http.Request, _ *web.Session) {
	if !s.needPost(w, r) {
		return
	}
	var req selReq
	if !readJSON(w, r, &req) {
		return
	}
	s.mu.Lock()
	// Evaluate the choice as sent so unknown ids are reported to the caller.
	res := s.idx.Evaluate(req.Selected)
	s.remember(req.Selected)
	s.mu.Unlock()
	web.JSON(w, 200, res)
}

func (s *Server) save(w http.ResponseWriter, r *http.Request, _ *web.Session) {
	if !s.needPost(w, r) {
		return
	}
	var req selReq
	if !readJSON(w, r, &req) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.scanState == "running" {
		web.JSON(w, 409, map[string]string{"error": "scan_running", "message": "A scan is running. Wait for it to finish, then save."})
		return
	}
	res := s.idx.Evaluate(req.Selected)
	for _, wn := range res.Warnings {
		if wn.Severity == "error" {
			web.JSON(w, 422, map[string]string{"error": "blocked", "message": "Fix the problems marked “Must fix” first: " + wn.Message})
			return
		}
	}
	if err := s.idx.Save(s.o.Out, req.Selected); err != nil {
		web.JSON(w, 500, map[string]string{"error": "save_failed", "message": "Could not save: " + redact.Text(err.Error())})
		return
	}
	s.remember(req.Selected)
	s.known = map[string]bool{}
	for _, it := range s.idx.Items {
		s.known[it.ID] = true
	}
	s.saved = &savedInfo{At: s.o.Now(), ReportTime: s.idx.R.GeneratedAt}
	web.JSON(w, 200, map[string]any{"ok": true})
}

// ---- scan -------------------------------------------------------------------

func (s *Server) scan(w http.ResponseWriter, r *http.Request, _ *web.Session) {
	if r.Method == http.MethodGet {
		web.JSON(w, 200, s.snapshot().Scan)
		return
	}
	var req selReq
	if !readJSON(w, r, &req) {
		return
	}
	s.mu.Lock()
	if s.scanReason != "" {
		msg := s.scanReason
		s.mu.Unlock()
		web.JSON(w, 409, map[string]string{"error": "scan_disabled", "message": msg})
		return
	}
	if s.scanState == "running" {
		s.mu.Unlock()
		web.JSON(w, 409, map[string]string{"error": "scan_running", "message": "A scan is already running."})
		return
	}
	s.remember(req.Selected)
	s.scanState, s.scanErr, s.scanStart, s.scanEnd = "running", "", s.o.Now(), time.Time{}
	s.mu.Unlock()
	go s.runScan()
	web.JSON(w, http.StatusAccepted, map[string]string{"state": "running"})
}

func (s *Server) runScan() {
	ctx, cancel := context.WithTimeout(s.rootCtx, s.o.ScanTimeout)
	defer cancel()
	rep, err := s.o.Scan(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scanEnd = s.o.Now()
	if err == nil && rep == nil {
		err = errors.New("the scan returned no report")
	}
	if err == nil {
		// Same host and a real scan, or the old report stays.
		if rep.Host.Hostname != s.idx.R.Host.Hostname {
			err = fmt.Errorf("the new scan is of %q, not %q", rep.Host.Hostname, s.idx.R.Host.Hostname)
		}
	}
	if err == nil {
		err = lostContainers(s.idx.R, rep)
	}
	if err == nil {
		err = report.WriteAtomic(s.o.ReportPath, rep)
		if err != nil {
			err = fmt.Errorf("could not write the new report: %w", err)
		}
	}
	if err != nil {
		s.scanState = "failed"
		s.scanErr = redact.Text(err.Error())
		return
	}
	old := s.idx
	nx := selection.Build(rep)
	sel, _ := nx.Reconcile(s.selected, keys(s.known))
	s.gone = s.gone[:0]
	for _, it := range old.Items {
		if !nx.Has(it.ID) {
			s.gone = append(s.gone, goneItem{ID: it.ID, Name: it.Name, Group: it.Group})
		}
	}
	s.idx, s.selected, s.scanState = nx, sel, "idle"
}

func runningContainers(r *report.Report) int {
	n := 0
	for _, p := range r.ComposeProjects {
		for _, sv := range p.Services {
			for _, c := range sv.Containers {
				if c.State == "running" {
					n++
				}
			}
		}
	}
	for _, u := range r.UnmanagedContainers {
		if u.State == "running" {
			n++
		}
	}
	return n
}

// lostContainers refuses a scan that no longer sees Docker, or sees nothing running where the
// report has running apps: a migration made from it would start nothing.
func lostContainers(old, nw *report.Report) error {
	if old.Host.Docker.Available && !nw.Host.Docker.Available {
		return errors.New("the new scan could not reach Docker, so it would lose every container. Check that Docker is running, then scan again")
	}
	if n := runningContainers(old); n > 0 && runningContainers(nw) == 0 {
		return fmt.Errorf("the new scan found no running container; the previous report has %d. Start your apps and scan again. If they are meant to be stopped, run sudo hopover scan in the terminal instead", n)
	}
	return nil
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// ---- next command -------------------------------------------------------------

var safeArg = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

func shq(s string) string {
	if safeArg.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// nextCommand is the exact command to run after saving. It is only text:
// nothing is generated or run from the page. Values Hopover cannot know are
// replaced by obvious placeholders that are listed alongside.
func (s *Server) nextCommand() (string, []string) {
	var ph []string
	oldHost := "REPLACE_WITH_OLD_SERVER_IP"
	for _, a := range s.idx.R.Host.Addresses {
		if a.Family == "ipv4" && a.Kind == "public" {
			oldHost = a.Address
			break
		}
	}
	if oldHost == "REPLACE_WITH_OLD_SERVER_IP" {
		ph = append(ph, oldHost)
	}
	fp := "REPLACE_WITH_HOST_KEY_FINGERPRINT"
	if s.idx.R.Host.Hostname == s.o.Hostname() {
		if f, ok := s.o.Fingerprint(); ok {
			fp = f
		}
	}
	if strings.HasPrefix(fp, "REPLACE") {
		ph = append(ph, fp)
	}
	run := "./hopover generate"
	if s.o.Sudo {
		run = "sudo " + run
	}
	cmd := strings.Join([]string{run,
		"--report " + shq(s.o.ReportPath),
		"--selection " + shq(s.o.Out),
		"--old-host " + shq(oldHost),
		"--ssh-key /root/hopover_key",
		"--old-host-fingerprint " + shq(fp),
		"--out migrate.sh"}, " \\\n  ")
	return cmd, ph
}

// hostKeyFingerprint computes the SHA256 fingerprint of this server's
// ed25519 host key from its public half (a public file, no secrets).
func hostKeyFingerprint() (string, bool) {
	b, err := os.ReadFile("/etc/ssh/ssh_host_ed25519_key.pub")
	if err != nil {
		return "", false
	}
	f := strings.Fields(string(b))
	if len(f) < 2 || f[0] != "ssh-ed25519" {
		return "", false
	}
	raw, err := base64.StdEncoding.DecodeString(f[1])
	if err != nil {
		return "", false
	}
	sum := sha256.Sum256(raw)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]), true
}
