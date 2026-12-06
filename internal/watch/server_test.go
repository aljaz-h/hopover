package watch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aljaz-h/hopover/internal/review"
)

// ---- helpers ----------------------------------------------------------------------

type client struct {
	t      *testing.T
	s      *Server
	cookie *http.Cookie
	csrf   string
}

func login(t *testing.T, s *Server) *client {
	t.Helper()
	c := &client{t: t, s: s}
	tok := s.Auth().NewLink()
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/?t="+tok, nil)
	r.Host = "127.0.0.1:8585"
	s.Handler().ServeHTTP(w, r)
	if w.Code != 303 {
		t.Fatalf("redeeming the link: %d", w.Code)
	}
	for _, ck := range w.Result().Cookies() {
		c.cookie = ck
	}
	var sess map[string]string
	json.Unmarshal(c.do("GET", "/api/session", nil, true).Body.Bytes(), &sess)
	c.csrf = sess["csrf"]
	return c
}

func (c *client) do(method, path string, body any, noCSRF ...bool) *httptest.ResponseRecorder {
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	r := httptest.NewRequest(method, path, rd)
	r.Host = "127.0.0.1:8585"
	if c.cookie != nil {
		r.AddCookie(c.cookie)
	}
	if method == "POST" {
		r.Header.Set("Content-Type", "application/json")
		if len(noCSRF) == 0 {
			r.Header.Set("X-CSRF-Token", c.csrf)
		}
	}
	w := httptest.NewRecorder()
	c.s.Handler().ServeHTTP(w, r)
	return w
}

const runID = "0123456789abcdef0123456789abcdef"
const nonce = "fedcba9876543210fedcba9876543210"

// asking makes the state look like a run that is alive and waiting at a question.
func asking(t *testing.T, d, id string) *exec.Cmd {
	t.Helper()
	sl := exec.Command("sleep", "60")
	if err := sl.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sl.Process.Kill(); sl.Wait() })
	os.WriteFile(filepath.Join(d, "run.pid"), []byte(fmt.Sprint(sl.Process.Pid)), 0o600)
	os.WriteFile(filepath.Join(d, "run.id"), []byte(runID+"\n"), 0o600)
	os.MkdirAll(filepath.Join(d, "approvals"), 0o700)
	os.WriteFile(filepath.Join(d, "approval-request.json"), []byte(fmt.Sprintf(`{"run_id":%q,"id":%q,"nonce":%q,"at":"2026-01-01T10:00:00Z"}`, runID, id, nonce)), 0o600)
	return sl
}

func approvals(d string) []string {
	es, _ := os.ReadDir(filepath.Join(d, "approvals"))
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

// ---- access ----------------------------------------------------------------------

func TestEverythingNeedsTheOneTimeLinkAndASession(t *testing.T) {
	_, s := state(t)
	for _, p := range []string{"/api/progress", "/api/session", "/api/review", "/api/dns"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", p, nil)
		r.Host = "127.0.0.1:1"
		s.Handler().ServeHTTP(w, r)
		if w.Code != 401 {
			t.Errorf("%s without a session: %d", p, w.Code)
		}
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/", nil)
	r.Host = "127.0.0.1:1"
	s.Handler().ServeHTTP(w, r)
	if w.Code != 401 || strings.Contains(w.Body.String(), "/assets/run.js") {
		t.Errorf("the page itself needs a session: %d", w.Code)
	}
	// A link works once.
	tok := s.Auth().NewLink()
	for i, want := range []int{303, 401} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/?t="+tok, nil)
		r.Host = "127.0.0.1:1"
		s.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("use %d of the link: %d, want %d", i+1, w.Code, want)
		}
	}
	// Foreign Host and Origin.
	c := login(t, s)
	r = httptest.NewRequest("GET", "/api/progress", nil)
	r.Host = "evil.example"
	r.AddCookie(c.cookie)
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Errorf("foreign host: %d", w.Code)
	}
	if got := c.do("GET", "/api/progress", nil).Code; got != 200 {
		t.Errorf("progress with a session: %d", got)
	}
}

func TestPostsNeedTheCSRFToken(t *testing.T) {
	d, s := state(t)
	asking(t, d, "cutover")
	c := login(t, s)
	for _, p := range []string{"/api/approve", "/api/review/build", "/api/review/apply", "/api/review/undo", "/api/dns/toggle", "/api/dns/check"} {
		if w := c.do("POST", p, map[string]any{"run_id": runID, "id": "cutover", "word": "cutover"}, true); w.Code != 403 {
			t.Errorf("POST %s without the CSRF token: %d", p, w.Code)
		}
	}
	if len(approvals(d)) != 0 {
		t.Error("nothing may be approved without the CSRF token")
	}
	for _, p := range []string{"/api/approve", "/api/review/apply"} {
		if w := c.do("GET", p, nil); w.Code == 200 {
			t.Errorf("GET %s must not work", p)
		}
	}
}

// ---- approval ---------------------------------------------------------------------

func TestApprovalIsOfferedOnlyForTheLiveRunAndOnlyForTheTwoQuestions(t *testing.T) {
	d, s := state(t)
	c := login(t, s)
	var p Progress
	get := func() Progress {
		var p Progress
		json.Unmarshal(c.do("GET", "/api/progress", nil).Body.Bytes(), &p)
		return p
	}
	// A request file with nothing alive behind it is not a question.
	os.MkdirAll(filepath.Join(d, "approvals"), 0o700)
	os.WriteFile(filepath.Join(d, "run.id"), []byte(runID), 0o600)
	os.WriteFile(filepath.Join(d, "approval-request.json"), []byte(fmt.Sprintf(`{"run_id":%q,"id":"cutover","nonce":%q}`, runID, nonce)), 0o600)
	if get().Approval != nil {
		t.Error("a stale request must not show")
	}
	asking(t, d, "cutover")
	p = get()
	if p.Approval == nil || p.Approval.ID != "cutover" || p.Approval.Word != "cutover" || p.Approval.RunID != runID {
		t.Fatalf("approval: %+v", p.Approval)
	}
	if strings.Contains(c.do("GET", "/api/progress", nil).Body.String(), nonce) {
		t.Error("the one-time code must never be sent to the browser")
	}
	// Another run's request.
	os.WriteFile(filepath.Join(d, "run.id"), []byte("ffffffffffffffffffffffffffffffff\n"), 0o600)
	if get().Approval != nil {
		t.Error("a request that belongs to another run must not show")
	}
	// Questions the page may not answer.
	os.WriteFile(filepath.Join(d, "run.id"), []byte(runID+"\n"), 0o600)
	for _, id := range []string{"rollback", "enable-jobs", "../x", ""} {
		os.WriteFile(filepath.Join(d, "approval-request.json"), []byte(fmt.Sprintf(`{"run_id":%q,"id":%q,"nonce":%q}`, runID, id, nonce)), 0o600)
		if get().Approval != nil {
			t.Errorf("question %q must stay terminal-only", id)
		}
		if w := c.do("POST", "/api/approve", map[string]string{"run_id": runID, "id": id, "word": id}); w.Code == 200 {
			t.Errorf("approving %q answered 200", id)
		}
	}
	if len(approvals(d)) != 0 {
		t.Errorf("nothing may be written for those: %v", approvals(d))
	}
}

func TestApproveWritesExactlyTheOneFileTheScriptWaitsFor(t *testing.T) {
	d, s := state(t)
	asking(t, d, "cutover")
	c := login(t, s)

	post := func(run, id, word string) *httptest.ResponseRecorder {
		return c.do("POST", "/api/approve", map[string]string{"run_id": run, "id": id, "word": word})
	}
	if w := post(runID, "cutover", "yes"); w.Code != 400 {
		t.Errorf("wrong word: %d", w.Code)
	}
	if w := post(runID, "cutover", ""); w.Code != 400 {
		t.Errorf("no word: %d", w.Code)
	}
	if w := post("ffffffffffffffffffffffffffffffff", "cutover", "cutover"); w.Code != 409 || !strings.Contains(w.Body.String(), "other_run") {
		t.Errorf("another run: %d %s", w.Code, w.Body)
	}
	if w := post(runID, "start", "start"); w.Code != 409 || !strings.Contains(w.Body.String(), "other_question") {
		t.Errorf("another question: %d %s", w.Code, w.Body)
	}
	if len(approvals(d)) != 0 {
		t.Fatalf("refusals must write nothing: %v", approvals(d))
	}
	if w := post(runID, "cutover", " cutover "); w.Code != 200 {
		t.Fatalf("the right approval: %d %s", w.Code, w.Body)
	}
	got := approvals(d)
	if len(got) != 1 || got[0] != runID+".cutover" {
		t.Fatalf("files: %v", got)
	}
	b, _ := os.ReadFile(filepath.Join(d, "approvals", runID+".cutover"))
	if string(b) != "approved "+runID+" cutover "+nonce+"\n" {
		t.Errorf("content: %q", b)
	}
	fi, _ := os.Stat(filepath.Join(d, "approvals", runID+".cutover"))
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	// The script removes it when used; once the question is gone nothing can be approved again.
	os.Remove(filepath.Join(d, "approvals", runID+".cutover"))
	os.Remove(filepath.Join(d, "approval-request.json"))
	if w := post(runID, "cutover", "cutover"); w.Code != 409 {
		t.Errorf("a second approval with no question open: %d", w.Code)
	}
	if len(approvals(d)) != 0 {
		t.Error("nothing may be written when no question is open")
	}
}

func TestApproveRefusesWhenTheScriptIsNoLongerRunningOrTheFolderIsASymlink(t *testing.T) {
	d, s := state(t)
	sl := asking(t, d, "start")
	c := login(t, s)
	sl.Process.Kill()
	sl.Wait()
	if w := c.do("POST", "/api/approve", map[string]string{"run_id": runID, "id": "start", "word": "start"}); w.Code != 409 {
		t.Errorf("dead run: %d", w.Code)
	}
	d2, s2 := state(t)
	asking(t, d2, "start")
	target := t.TempDir()
	os.RemoveAll(filepath.Join(d2, "approvals"))
	os.Symlink(target, filepath.Join(d2, "approvals"))
	c2 := login(t, s2)
	if w := c2.do("POST", "/api/approve", map[string]string{"run_id": runID, "id": "start", "word": "start"}); w.Code != 409 {
		t.Errorf("symlinked approvals folder: %d", w.Code)
	}
	if es, _ := os.ReadDir(target); len(es) != 0 {
		t.Error("nothing may be written through a symlink")
	}
}

// ---- downtime ---------------------------------------------------------------------

func TestDowntimeOnlyForAVerifiedRunWithBothMarks(t *testing.T) {
	d, s := state(t)
	c := login(t, s)
	get := func() Progress {
		var p Progress
		json.Unmarshal(c.do("GET", "/api/progress", nil).Body.Bytes(), &p)
		return p
	}
	os.WriteFile(filepath.Join(d, "downtime-start"), []byte("1700000000000\n"), 0o600)
	os.WriteFile(filepath.Join(d, "downtime-end"), []byte("1700000042500\n"), 0o600)
	if p := get(); p.Downtime != nil || p.Verified {
		t.Errorf("no figure before verification: %+v", p)
	}
	// verification failed: events say so, even though both files exist from an earlier pass
	ev := "2026-01-01T10:00:00Z\tstart\tverify\tv\n2026-01-01T10:00:09Z\tfail\tverify\texit 1\n"
	os.WriteFile(filepath.Join(d, "events.log"), []byte(ev), 0o600)
	if p := get(); p.Downtime != nil {
		t.Errorf("no figure when verification failed: %+v", p.Downtime)
	}
	os.WriteFile(filepath.Join(d, "events.log"), []byte("2026-01-01T10:00:00Z\tstart\tverify\tv\n2026-01-01T10:00:09Z\tdone\tverify\t\n"), 0o600)
	p := get()
	if !p.Verified || p.Downtime == nil || p.Downtime.Ms != 42500 {
		t.Errorf("verified: %+v %+v", p.Verified, p.Downtime)
	}
	os.Remove(filepath.Join(d, "downtime-end"))
	if p := get(); p.Downtime != nil {
		t.Error("no figure without the end mark")
	}
	os.WriteFile(filepath.Join(d, "downtime-end"), []byte("1699999999000\n"), 0o600)
	if p := get(); p.Downtime != nil {
		t.Error("an end before the start is nonsense, not a figure")
	}
	os.WriteFile(filepath.Join(d, "downtime-end"), []byte("not a number"), 0o600)
	if p := get(); p.Downtime != nil {
		t.Error("garbage is not a figure")
	}
}

// ---- review -----------------------------------------------------------------------

type fakeNPM struct {
	patched []string
	host    string
}

func (f *fakeNPM) List(string) ([]map[string]any, error) { return nil, nil }
func (f *fakeNPM) Get(kind string, id int) (map[string]any, error) {
	if f.host == "" {
		f.host = "203.0.113.9"
	}
	return map[string]any{"forward_host": f.host}, nil
}
func (f *fakeNPM) Patch(kind string, id int, fields map[string]any) error {
	f.patched = append(f.patched, fmt.Sprint(fields))
	f.host, _ = fields["forward_host"].(string)
	return nil
}

func reviewServer(t *testing.T) (*Server, string, string) {
	t.Helper()
	d, _ := state(t)
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "srv"), 0o755)
	yml := "services:\n  web:\n    environment:\n      HOST: 203.0.113.9\n    image: nginx\n"
	os.WriteFile(filepath.Join(root, "srv", "docker-compose.yml"), []byte(yml), 0o644)
	os.WriteFile(filepath.Join(root, "srv", "app.conf"), []byte("upstream 203.0.113.9\n"), 0o644)
	os.WriteFile(filepath.Join(root, "srv", ".env"), []byte("API_TOKEN=abcDEF1234567890abcDEF\n"), 0o600)
	plan := filepath.Join(t.TempDir(), "plan.json")
	built := 0
	mk := func() *review.Plan {
		built++
		p := &review.Plan{SchemaVersion: review.SchemaVersion, CreatedAt: "2026-01-01T10:00:00Z", Root: root, Notes: []string{"a note"},
			DNS: []review.DNSRecord{{Name: "app.example.test", Type: "A", Value: "198.51.100.7"}, {Name: "app.example.test", Type: "AAAA", Value: "2001:db8::7"}},
			Changes: []review.Change{
				{ID: "c001", Kind: "file", Reason: "ip", File: "/srv/docker-compose.yml", Line: 4, Applicable: true, Before: js("      HOST: 203.0.113.9"), After: js("      HOST: 198.51.100.7")},
				{ID: "c002", Kind: "file", Reason: "ip", File: "/srv/app.conf", Line: 1, Applicable: true, Before: js("upstream 203.0.113.9"), After: js("upstream 198.51.100.7")},
				{ID: "c003", Kind: "file", Reason: "ip", File: "/srv/.env", Line: 1, Applicable: false, Manual: "this line holds a secret, so it is not shown or changed automatically: edit it yourself", Before: js("API_TOKEN=[REDACTED]"), After: js("API_TOKEN=[REDACTED]")},
				{ID: "c004", Kind: "npm", Reason: "ip", NPMKind: "proxy-host", NPMID: 1, Field: "forward_host", Name: "app", Applicable: true, Before: js("203.0.113.9"), After: js("198.51.100.7")},
			}}
		return p
	}
	fn := &fakeNPM{}
	s, err := NewWith(d, Options{Review: &Review{PlanPath: plan,
		Build: func(ctx context.Context) (*review.Plan, error) { return mk(), nil },
		NPM:   func() (review.NPM, error) { return fn, nil }},
		Lookup: func(ctx context.Context, network, host string) ([]string, error) {
			lookups = append(lookups, network+" "+host)
			if network == "ip4" {
				return []string{"198.51.100.7"}, nil
			}
			return []string{"2001:db8::1"}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	return s, root, plan
}

var lookups []string

func js(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

func TestReviewNotSetUpIsExplainedNotAnError(t *testing.T) {
	_, s := state(t)
	c := login(t, s)
	var rv reviewOut
	json.Unmarshal(c.do("GET", "/api/review", nil).Body.Bytes(), &rv)
	if rv.Configured || rv.HasPlan || !strings.Contains(rv.Message, "not set up") {
		t.Errorf("%+v", rv)
	}
	if w := c.do("POST", "/api/review/apply", map[string]any{"ids": []string{"c001"}}); w.Code != 409 {
		t.Errorf("apply without a review set up: %d", w.Code)
	}
}

func TestReviewBuildShowApplyEditUndo(t *testing.T) {
	s, root, planPath := reviewServer(t)
	c := login(t, s)
	view := func() reviewOut {
		var rv reviewOut
		json.Unmarshal(c.do("GET", "/api/review", nil).Body.Bytes(), &rv)
		return rv
	}
	if rv := view(); !rv.Configured || rv.HasPlan || !rv.CanBuild {
		t.Fatalf("before a plan: %+v", rv)
	}
	if w := c.do("POST", "/api/review/build", nil); w.Code != 200 {
		t.Fatalf("build: %d %s", w.Code, w.Body)
	}
	if fi, err := os.Stat(planPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the plan must be saved with mode 600: %v", err)
	}
	rv := view()
	if !rv.HasPlan || len(rv.Changes) != 4 {
		t.Fatalf("plan: %+v", rv)
	}
	byID := map[string]changeOut{}
	for _, c := range rv.Changes {
		byID[c.ID] = c
	}
	if !byID["c001"].Editable || !byID["c004"].Editable || byID["c003"].Editable {
		t.Errorf("editable flags: %+v", byID)
	}
	if strings.Contains(c.do("GET", "/api/review", nil).Body.String(), "abcDEF1234567890") {
		t.Error("a secret must never reach the page")
	}

	// Refused edits change nothing.
	bad := map[string]map[string]string{
		"secret line":      {"c003": "API_TOKEN=x"},
		"secret value":     {"c002": "token=abcDEF1234567890abcDEF"},
		"two lines":        {"c002": "a\nb"},
		"broken YAML":      {"c001": "      HOST: [198.51.100.7"},
		"unknown change":   {"c999": "x"},
		"not yet selected": {"c004": "ok.internal"},
	}
	for name, ed := range bad {
		ids := []string{"c001", "c002"}
		if name == "secret line" {
			ids = []string{"c003"}
		}
		if name == "unknown change" {
			ids = []string{"c999"}
		}
		w := c.do("POST", "/api/review/apply", map[string]any{"ids": ids, "edits": ed})
		if w.Code == 200 && name != "not yet selected" {
			t.Errorf("%s: answered 200 %s", name, w.Body)
		}
		if name == "not yet selected" && w.Code != 400 {
			t.Errorf("an edit for an unselected change: %d", w.Code)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(root, "srv", "app.conf")); string(b) != "upstream 203.0.113.9\n" {
		t.Fatalf("a refused edit changed a file: %q", b)
	}

	// An edit in place of the proposal, and a plain change.
	w := c.do("POST", "/api/review/apply", map[string]any{"ids": []string{"c001", "c002"}, "edits": map[string]string{"c002": "upstream 198.51.100.8"}})
	if w.Code != 200 {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "srv", "app.conf")); string(b) != "upstream 198.51.100.8\n" {
		t.Errorf("the edited text must be what is written: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "srv", "docker-compose.yml")); !strings.Contains(string(b), "HOST: 198.51.100.7") {
		t.Errorf("compose: %q", b)
	}
	rv = view()
	if rv.Applied != 2 {
		t.Errorf("applied count %d", rv.Applied)
	}
	for _, ch := range rv.Changes {
		if (ch.ID == "c001" || ch.ID == "c002") != ch.Applied {
			t.Errorf("applied flag of %s: %v", ch.ID, ch.Applied)
		}
	}
	// The saved plan still holds the proposal, not the edit.
	if p, _ := review.LoadPlan(planPath); string(p.Changes[1].After) != `"upstream 198.51.100.7"` {
		t.Errorf("the saved plan must keep the proposal: %s", p.Changes[1].After)
	}
	// Manual changes are never applied.
	w = c.do("POST", "/api/review/apply", map[string]any{"ids": []string{"c003"}})
	var res struct{ Failed map[string]string }
	json.Unmarshal(w.Body.Bytes(), &res)
	if res.Failed["c003"] == "" {
		t.Errorf("a manual change must be refused: %s", w.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "srv", ".env")); !strings.HasPrefix(string(b), "API_TOKEN=abcDEF") {
		t.Error(".env must be untouched")
	}
	// Undo.
	if w := c.do("POST", "/api/review/undo", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"errors":[]`) {
		t.Fatalf("undo: %d %s", w.Code, w.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "srv", "app.conf")); string(b) != "upstream 203.0.113.9\n" {
		t.Errorf("not restored: %q", b)
	}
	if rv := view(); rv.Applied != 0 {
		t.Errorf("after undo: %d applied", rv.Applied)
	}
}

func TestReviewNPMChangeNeedsLoginAndWorks(t *testing.T) {
	s, _, _ := reviewServer(t)
	c := login(t, s)
	c.do("POST", "/api/review/build", nil)
	w := c.do("POST", "/api/review/apply", map[string]any{"ids": []string{"c004"}})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Body.String(), `"applied":["c004"]`) {
		t.Errorf("npm: %s", w.Body)
	}
	// With no NPM configured the page says so instead of guessing.
	s.rev.NPM = nil
	if w := c.do("POST", "/api/review/apply", map[string]any{"ids": []string{"c004"}}); w.Code != 409 || !strings.Contains(w.Body.String(), "no_npm") {
		t.Errorf("no npm: %d %s", w.Code, w.Body)
	}
}

// ---- DNS check -------------------------------------------------------------------

func TestDNSCheckIsOffUntilTurnedOnAndLooksUpOnlyThePlansNames(t *testing.T) {
	lookups = nil
	s, _, _ := reviewServer(t)
	c := login(t, s)
	c.do("POST", "/api/review/build", nil)
	if w := c.do("POST", "/api/dns/check", map[string]any{"names": []string{"evil.example"}}); w.Code != 403 {
		t.Fatalf("the check must be off by default: %d", w.Code)
	}
	if len(lookups) != 0 {
		t.Fatalf("nothing may be looked up while off: %v", lookups)
	}
	var st map[string]bool
	json.Unmarshal(c.do("GET", "/api/dns", nil).Body.Bytes(), &st)
	if st["on"] {
		t.Error("off by default")
	}
	if w := c.do("POST", "/api/dns/toggle", map[string]bool{"on": true}); w.Code != 200 {
		t.Fatal(w.Code)
	}
	w := c.do("POST", "/api/dns/check", map[string]any{"names": []string{"evil.example"}})
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for _, l := range lookups {
		if !strings.HasSuffix(l, " app.example.test") {
			t.Errorf("looked up something that is not in the plan: %q", l)
		}
	}
	var out struct{ Results []dnsResult }
	json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Results) != 2 || !out.Results[0].Match || out.Results[1].Match {
		t.Errorf("results: %+v", out.Results)
	}
	// Turning it off again stops lookups.
	c.do("POST", "/api/dns/toggle", map[string]bool{"on": false})
	lookups = nil
	if w := c.do("POST", "/api/dns/check", nil); w.Code != 403 || len(lookups) != 0 {
		t.Errorf("off again: %d %v", w.Code, lookups)
	}
}

func TestApplyWaitsForTheCutoversFinalCopy(t *testing.T) {
	s, root, _ := reviewServer(t)
	c := login(t, s)
	c.do("POST", "/api/review/build", nil)
	manifest := "cut-stop-apps\tcutover\tstop apps\ncut-final-sync\tcutover\tfinal copy\nverify\tverify\tv\n"
	os.WriteFile(filepath.Join(s.state, "steps.tsv"), []byte(manifest), 0o600)
	var rv reviewOut
	json.Unmarshal(c.do("GET", "/api/review", nil).Body.Bytes(), &rv)
	if rv.Blocked == "" || len(rv.Changes) != 4 {
		t.Fatalf("the plan must be visible but apply blocked: %+v", rv)
	}
	if w := c.do("POST", "/api/review/apply", map[string]any{"ids": []string{"c002"}}); w.Code != 409 || !strings.Contains(w.Body.String(), "too_early") {
		t.Errorf("apply before the final copy: %d %s", w.Code, w.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "srv", "app.conf")); string(b) != "upstream 203.0.113.9\n" {
		t.Error("nothing may be written before the final copy")
	}
	os.MkdirAll(filepath.Join(s.state, "done"), 0o700)
	os.WriteFile(filepath.Join(s.state, "done", "cut-final-sync"), []byte("x"), 0o600)
	if w := c.do("POST", "/api/review/apply", map[string]any{"ids": []string{"c002"}}); w.Code != 200 {
		t.Errorf("after the final copy: %d %s", w.Code, w.Body)
	}
}
