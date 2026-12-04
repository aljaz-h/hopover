package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aljaz-h/hopover/internal/report"
	"github.com/aljaz-h/hopover/internal/selection"
	"github.com/aljaz-h/hopover/internal/web"
)

type env struct {
	t      *testing.T
	srv    *Server
	ts     *httptest.Server
	c      *http.Client
	csrf   string
	dir    string
	scanFn func(ctx context.Context) (*report.Report, error)
}

func golden(t *testing.T) *report.Report {
	r, err := selection.LoadReport("../../testdata/golden/report.json")
	if err != nil {
		t.Fatal(err)
	}
	r.Scan.Live, r.Scan.Root = true, "/"
	return r
}

func newEnv(t *testing.T, mut func(*report.Report), noScan bool) *env {
	e := &env{t: t, dir: t.TempDir()}
	r := golden(t)
	if mut != nil {
		mut(r)
	}
	rp := filepath.Join(e.dir, "report.json")
	if err := report.Write(rp, r); err != nil {
		t.Fatal(err)
	}
	o := Options{ReportPath: rp, Out: filepath.Join(e.dir, "sel.json"), Hostname: func() string { return r.Host.Hostname },
		Fingerprint: func() (string, bool) { return "SHA256:abc", true }}
	if !noScan {
		o.Scan = func(ctx context.Context) (*report.Report, error) { return e.scanFn(ctx) }
	}
	srv, err := New(selection.Build(r), o)
	if err != nil {
		t.Fatal(err)
	}
	e.srv = srv
	e.ts = httptest.NewServer(srv.Handler())
	t.Cleanup(func() { e.ts.Close(); srv.Close() })
	jar, _ := cookiejar.New(nil)
	e.c = &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return e
}

func (e *env) login() {
	resp, err := e.c.Get(e.ts.URL + "/?t=" + e.srv.Auth().NewLink())
	if err != nil {
		e.t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 303 {
		e.t.Fatalf("login: %d", resp.StatusCode)
	}
	var s struct{ CSRF string }
	e.do("GET", "/api/session", nil, &s)
	e.csrf = s.CSRF
}

func (e *env) do(method, path string, body any, out any) int {
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, e.ts.URL+path, rd)
	if method == "POST" {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", e.csrf)
	}
	resp, err := e.c.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

func (e *env) state() stateOut {
	var st stateOut
	if c := e.do("GET", "/api/state", nil, &st); c != 200 {
		e.t.Fatalf("state: %d", c)
	}
	return st
}

func TestPageNeedsLinkAndAPIsNeedSession(t *testing.T) {
	e := newEnv(t, nil, false)
	resp, _ := http.Get(e.ts.URL + "/")
	b := new(bytes.Buffer)
	b.ReadFrom(resp.Body)
	if resp.StatusCode != 401 || !strings.Contains(b.String(), "Enter") {
		t.Fatalf("page without link: %d", resp.StatusCode)
	}
	for _, p := range []string{"/api/state", "/api/session", "/api/scan"} {
		r, _ := http.Get(e.ts.URL + p)
		if r.StatusCode != 401 {
			t.Errorf("%s without session: %d", p, r.StatusCode)
		}
	}
	// A bad or reused link gives a clear page and no session.
	r, _ := http.Get(e.ts.URL + "/?t=nonsense")
	if r.StatusCode != 401 {
		t.Errorf("bad link: %d", r.StatusCode)
	}
	e.login()
	resp, _ = e.c.Get(e.ts.URL + "/")
	if resp.StatusCode != 200 {
		t.Fatalf("page with session: %d", resp.StatusCode)
	}
	if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Error("security headers missing on the page")
	}
	// The token is not left in the URL: login answered with a redirect to /.
	tok := e.srv.Auth().NewLink()
	r, _ = e.c.Get(e.ts.URL + "/?t=" + tok)
	if loc := r.Header.Get("Location"); loc != "/" {
		t.Errorf("redirect to %q keeps the token", loc)
	}
	r, _ = (&http.Client{}).Get(e.ts.URL + "/?t=" + tok) // burned
	if r.StatusCode != 401 {
		t.Errorf("link worked twice: %d", r.StatusCode)
	}
}

func TestPostsNeedCSRF(t *testing.T) {
	e := newEnv(t, nil, false)
	e.login()
	good := e.csrf
	for _, p := range []string{"/api/evaluate", "/api/save", "/api/scan"} {
		e.csrf = ""
		if c := e.do("POST", p, map[string]any{"selected": []string{}}, nil); c != 403 {
			t.Errorf("%s without csrf: %d", p, c)
		}
	}
	e.csrf = good
	if _, err := os.Stat(e.srv.o.Out); err == nil {
		t.Fatal("a refused save wrote the file")
	}
	// Cross-origin POST is stopped before anything else.
	req, _ := http.NewRequest("POST", e.ts.URL+"/api/save", strings.NewReader("{}"))
	req.Header.Set("Origin", "http://evil.example")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", good)
	resp, _ := e.c.Do(req)
	if resp.StatusCode != 403 {
		t.Errorf("cross-origin: %d", resp.StatusCode)
	}
}

func TestSaveWritesFileAndShowsNextCommand(t *testing.T) {
	e := newEnv(t, nil, false)
	e.login()
	st := e.state()
	if st.Saved != nil {
		t.Fatal("fresh state claims a saved selection")
	}
	if c := e.do("POST", "/api/save", map[string]any{"selected": st.Selected}, nil); c != 200 {
		t.Fatalf("save: %d", c)
	}
	st = e.state()
	if st.Saved == nil || !st.Saved.ForThisScan {
		t.Fatalf("saved: %+v", st.Saved)
	}
	cmd := st.Saved.Command
	for _, want := range []string{"./hopover generate", "--report ", "--selection ", "--old-host 203.0.113.10", "--ssh-key /root/hopover_key", "--old-host-fingerprint SHA256:abc", "--out migrate.sh"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command lacks %q:\n%s", want, cmd)
		}
	}
	if len(st.Saved.Placeholder) != 0 {
		t.Errorf("placeholders although everything is known: %v", st.Saved.Placeholder)
	}
	f, err := selection.LoadSelection(e.srv.o.Out)
	if err != nil || f.ReportTime != golden(t).GeneratedAt || len(f.Known) == 0 {
		t.Fatalf("file: %+v %v", f, err)
	}
	if fi, _ := os.Stat(e.srv.o.Out); fi.Mode().Perm() != 0o600 {
		t.Errorf("selection file mode %v", fi.Mode().Perm())
	}
	// Nothing was generated.
	if _, err := os.Stat(filepath.Join(e.dir, "migrate.sh")); err == nil {
		t.Error("migrate.sh was written from the UI")
	}
}

func TestNextCommandPlaceholdersAndQuoting(t *testing.T) {
	e := newEnv(t, func(r *report.Report) {
		var keep []report.IfaceAddr
		for _, a := range r.Host.Addresses {
			if a.Kind != "public" || a.Family != "ipv4" {
				keep = append(keep, a)
			}
		}
		r.Host.Addresses = keep
	}, false)
	e.srv.o.Fingerprint = func() (string, bool) { return "", false }
	e.srv.o.Out = filepath.Join(e.dir, "it's here.json")
	e.login()
	st := e.state()
	e.do("POST", "/api/save", map[string]any{"selected": st.Selected}, nil)
	st = e.state()
	if len(st.Saved.Placeholder) != 2 {
		t.Fatalf("placeholders: %v", st.Saved.Placeholder)
	}
	if !strings.Contains(st.Saved.Command, `'`+filepath.Join(e.dir, "it")+`'\''s here.json'`) {
		t.Errorf("path not shell-quoted:\n%s", st.Saved.Command)
	}
}

func TestSaveRefusesErrorsAndUnknownIDs(t *testing.T) {
	e := newEnv(t, nil, false)
	e.login()
	sel := []string{}
	for _, id := range e.state().Selected {
		if !strings.HasPrefix(id, "postgres:") {
			sel = append(sel, id)
		}
	}
	if c := e.do("POST", "/api/save", map[string]any{"selected": sel}, nil); c != 422 {
		t.Errorf("project without its database saved: %d", c)
	}
	if c := e.do("POST", "/api/save", map[string]any{"selected": []string{"project:nope"}}, nil); c != 422 {
		t.Errorf("unknown id saved: %d", c)
	}
	if _, err := os.Stat(e.srv.o.Out); err == nil {
		t.Error("file written despite refusal")
	}
}

func TestSelectionSurvivesReload(t *testing.T) {
	e := newEnv(t, nil, false)
	e.login()
	e.do("POST", "/api/evaluate", map[string]any{"selected": []string{"project:app1"}}, nil)
	if got := e.state().Selected; len(got) != 1 || got[0] != "project:app1" {
		t.Errorf("selected after reload: %v", got)
	}
}

func TestScanAgainKeepsSelectionByIDAndFlagsNewItems(t *testing.T) {
	e := newEnv(t, nil, false)
	e.scanFn = func(ctx context.Context) (*report.Report, error) {
		n := golden(t)
		n.GeneratedAt = "2030-01-01T00:00:00Z"
		np := n.ComposeProjects[0]
		np.ID, np.Name = "project:brandnew", "brandnew"
		n.ComposeProjects = append(n.ComposeProjects[1:], np) // app1 gone, brandnew added
		return n, nil
	}
	e.login()
	before := e.state()
	if c := e.do("POST", "/api/save", map[string]any{"selected": before.Selected}, nil); c != 200 {
		t.Fatal(c)
	}
	e.do("POST", "/api/evaluate", map[string]any{"selected": []string{"project:whoami", "project:app1", "volume:app1_pgdata"}}, nil)
	if c := e.do("POST", "/api/scan", map[string]any{"selected": []string{"project:whoami", "project:app1", "volume:app1_pgdata"}}, nil); c != 202 {
		t.Fatalf("scan: %d", c)
	}
	var st stateOut
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st = e.state()
		if st.Scan.State != "running" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st.Scan.State != "idle" || st.Report.GeneratedAt != "2030-01-01T00:00:00Z" {
		t.Fatalf("scan state %+v", st.Scan)
	}
	has := func(ids []string, id string) bool {
		for _, i := range ids {
			if i == id {
				return true
			}
		}
		return false
	}
	if !has(st.Selected, "project:whoami") || !has(st.Selected, "volume:app1_pgdata") {
		t.Errorf("kept selection lost: %v", st.Selected)
	}
	if has(st.Selected, "project:app1") {
		t.Error("a project that disappeared is still selected")
	}
	if has(st.Selected, "project:brandnew") {
		t.Error("new item was selected")
	}
	var newFlag bool
	for _, it := range st.Items {
		if it.ID == "project:brandnew" {
			newFlag = it.New
		} else if it.New {
			t.Errorf("%s wrongly flagged new", it.ID)
		}
	}
	if !newFlag {
		t.Error("new item not flagged")
	}
	if len(st.Gone) != 1 || st.Gone[0].ID != "project:app1" {
		t.Errorf("gone: %+v", st.Gone)
	}
	// The old saved selection no longer matches this scan, so no command is offered.
	if st.Saved == nil || st.Saved.ForThisScan || st.Saved.Command != "" {
		t.Errorf("saved info after rescan: %+v", st.Saved)
	}
	// The new report was written to disk.
	r2, err := selection.LoadReport(e.srv.o.ReportPath)
	if err != nil || r2.GeneratedAt != "2030-01-01T00:00:00Z" {
		t.Errorf("report on disk: %v %v", r2, err)
	}
	if fi, _ := os.Stat(e.srv.o.ReportPath); fi.Mode().Perm() != 0o600 {
		t.Errorf("report mode %v", fi.Mode().Perm())
	}
}

func TestFailedScanKeepsPreviousReport(t *testing.T) {
	e := newEnv(t, nil, false)
	e.scanFn = func(ctx context.Context) (*report.Report, error) {
		return nil, errors.New("docker daemon unreachable, token=hunter2hunter2hunter2")
	}
	e.login()
	disk, _ := os.ReadFile(e.srv.o.ReportPath)
	e.do("POST", "/api/scan", map[string]any{"selected": e.state().Selected}, nil)
	var st stateOut
	for i := 0; i < 200; i++ {
		st = e.state()
		if st.Scan.State != "running" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st.Scan.State != "failed" || st.Scan.Error == "" {
		t.Fatalf("scan: %+v", st.Scan)
	}
	if strings.Contains(st.Scan.Error, "hunter2") {
		t.Error("secret in the error shown to the browser")
	}
	after, _ := os.ReadFile(e.srv.o.ReportPath)
	if !bytes.Equal(disk, after) {
		t.Error("report on disk changed after a failed scan")
	}
	if len(st.Items) == 0 {
		t.Error("previous report no longer shown")
	}
}

func TestOnlyOneScanAtATime(t *testing.T) {
	e := newEnv(t, nil, false)
	var mu sync.Mutex
	runs := 0
	release := make(chan struct{})
	e.scanFn = func(ctx context.Context) (*report.Report, error) {
		mu.Lock()
		runs++
		mu.Unlock()
		<-release
		return golden(t), nil
	}
	e.login()
	if c := e.do("POST", "/api/scan", map[string]any{}, nil); c != 202 {
		t.Fatal(c)
	}
	if c := e.do("POST", "/api/scan", map[string]any{}, nil); c != 409 {
		t.Errorf("second scan: %d", c)
	}
	if c := e.do("POST", "/api/save", map[string]any{"selected": []string{}}, nil); c != 409 {
		t.Errorf("save during scan: %d", c)
	}
	close(release)
	for i := 0; i < 200 && e.state().Scan.State == "running"; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if runs != 1 {
		t.Errorf("scan ran %d times", runs)
	}
}

func TestScanDisabledWhenNotThisServer(t *testing.T) {
	e := newEnv(t, nil, false)
	e.srv.o.Hostname = func() string { return "some-other-host" }
	e.srv.scanReason = e.srv.scanDisabled()
	e.login()
	st := e.state()
	if st.Scan.Enabled || !strings.Contains(st.Scan.DisabledReason, "some-other-host") {
		t.Errorf("scan: %+v", st.Scan)
	}
	called := false
	e.scanFn = func(context.Context) (*report.Report, error) { called = true; return golden(t), nil }
	if c := e.do("POST", "/api/scan", map[string]any{}, nil); c != 409 || called {
		t.Errorf("scan ran on the wrong host: %d", c)
	}
	e2 := newEnv(t, nil, true)
	e2.login()
	if e2.state().Scan.Enabled {
		t.Error("--no-scan still offers scanning")
	}
}

func TestScanOfAnotherHostIsRejected(t *testing.T) {
	e := newEnv(t, nil, false)
	e.scanFn = func(context.Context) (*report.Report, error) {
		n := golden(t)
		n.Host.Hostname = "other"
		return n, nil
	}
	e.login()
	e.do("POST", "/api/scan", map[string]any{}, nil)
	var st stateOut
	for i := 0; i < 200; i++ {
		if st = e.state(); st.Scan.State != "running" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st.Scan.State != "failed" || st.Report.Hostname != "sample-vps" {
		t.Errorf("%+v %s", st.Scan, st.Report.Hostname)
	}
}

func TestEarlierSelectionFileIsLoadedByID(t *testing.T) {
	r := golden(t)
	dir := t.TempDir()
	sel := filepath.Join(dir, "sel.json")
	idx := selection.Build(r)
	if err := idx.Save(sel, []string{"project:whoami"}); err != nil {
		t.Fatal(err)
	}
	r2 := golden(t)
	r2.GeneratedAt = "2031-01-01T00:00:00Z"
	np := r2.ComposeProjects[0]
	np.ID, np.Name = "project:fresh", "fresh"
	r2.ComposeProjects = append(r2.ComposeProjects, np)
	s, err := New(selection.Build(r2), Options{ReportPath: filepath.Join(dir, "r.json"), Out: sel, Hostname: func() string { return "x" }})
	if err != nil {
		t.Fatal(err)
	}
	st := s.snapshot()
	if len(st.Selected) != 1 || st.Selected[0] != "project:whoami" {
		t.Errorf("selected: %v", st.Selected)
	}
	if st.Restored == "" || st.Saved != nil {
		t.Errorf("restored=%q saved=%v", st.Restored, st.Saved)
	}
	for _, it := range st.Items {
		if (it.ID == "project:fresh") != it.New {
			t.Errorf("%s new=%v", it.ID, it.New)
		}
	}
}

var _ = web.CSP
