package review

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aljaz-h/hopover/internal/npmapi"
	"github.com/aljaz-h/hopover/internal/report"
)

func TestReplaceIP(t *testing.T) {
	for _, c := range []struct {
		in, old, want string
		n             int
	}{
		{"host: 203.0.113.5", "203.0.113.5", "198.51.100.7", 1},
		{"203.0.113.50", "203.0.113.5", "X", 0},
		{"1203.0.113.5", "203.0.113.5", "X", 0},
		{"x 203.0.113.5.", "203.0.113.5", "X", 1},
		{"203.0.113.5.4", "203.0.113.5", "X", 0},
		{"a=203.0.113.5:8080 b=203.0.113.5", "203.0.113.5", "N", 2},
		{"[2001:DB8::1]:443", "2001:db8::1", "2001:db8::9", 1},
		{"2001:db8::10", "2001:db8::1", "X", 0},
		{"2001:db8::1:80", "2001:db8::1", "X", 0},
		{"nothing", "203.0.113.5", "X", 0},
	} {
		got, n := ReplaceIP(c.in, c.old, c.want)
		if n != c.n || (n == 0 && got != c.in) {
			t.Errorf("ReplaceIP(%q,%q): %q %d, want %d", c.in, c.old, got, n, c.n)
		}
	}
	if got, _ := ReplaceIP("server 203.0.113.5;", "203.0.113.5", "198.51.100.7"); got != "server 198.51.100.7;" {
		t.Errorf("%q", got)
	}
}

func TestReplaceDomain(t *testing.T) {
	for _, c := range []struct {
		in, want string
		n        int
	}{
		{"https://app.old.com/x", "https://app.new.org/x", 1},
		{"old.com", "new.org", 1},
		{"OLD.com,www.old.com", "new.org,www.new.org", 2},
		{"notold.com", "notold.com", 0},
		{"old.com.evil.org", "old.com.evil.org", 0},
		{"old.community", "old.community", 0},
		{"mail@old.com.", "mail@new.org.", 1},
	} {
		got, n := ReplaceDomain(c.in, "old.com", "new.org")
		if got != c.want || n != c.n {
			t.Errorf("ReplaceDomain(%q) = %q %d, want %q %d", c.in, got, n, c.want, c.n)
		}
	}
}

// ---- fixture ------------------------------------------------------------------

func fixture(t *testing.T) (root string, r *report.Report, sel []string) {
	t.Helper()
	root = t.TempDir()
	w := func(p, body string, mode os.FileMode) {
		full := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	w("srv/app1/docker-compose.yml", "services:\n  web:\n    environment:\n      - PUBLIC_URL=https://app.old.com\n      - DB_PASSWORD=hunter2canary\n    extra_hosts:\n      - \"db:203.0.113.5\"\n# old 203.0.113.5 in a comment\n", 0o640)
	w("srv/app1/.env", "API_HOST=203.0.113.5\nAPI_TOKEN=CanaryTokenZZ203.0.113.5\nDATABASE_URL=postgres://u:CanaryPw@203.0.113.5/db\n", 0o600)
	w("srv/app1/config.yml", "bind: 203.0.113.50\nserver: 203.0.113.5\n", 0o644)
	w("srv/app1/blob.bin", "\x00\x01203.0.113.5", 0o644)
	w("srv/app1/pgdata/PG_VERSION", "203.0.113.5", 0o644)
	os.Symlink("/etc/passwd", filepath.Join(root, "srv/app1/link.txt"))
	r = &report.Report{SchemaVersion: 1, GeneratedAt: "t",
		Host:            report.HostInfo{Addresses: []report.IfaceAddr{{Family: "ipv4", Address: "203.0.113.5", Kind: "public"}, {Family: "ipv4", Address: "10.0.0.2", Kind: "private"}}},
		ComposeProjects: []report.ComposeProject{{ID: "project:app1", Name: "app1", WorkingDir: "/srv/app1"}},
		Databases:       report.Databases{Postgres: []report.Postgres{{ID: "postgres:app1/db", DataPath: "/srv/app1/pgdata"}}}}
	return root, r, []string{"project:app1"}
}

func build(t *testing.T, root string, r *report.Report, sel []string, api NPM, doms ...Pair) *Plan {
	t.Helper()
	p, err := Build(Options{Report: r, Selected: sel, Root: root, NewIPv4: "198.51.100.7", Domains: doms, NPM: api})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func find(p *Plan, file string, line int) *Change {
	for i := range p.Changes {
		if p.Changes[i].File == file && p.Changes[i].Line == line {
			return &p.Changes[i]
		}
	}
	return nil
}

func TestPlanFiles(t *testing.T) {
	root, r, sel := fixture(t)
	p := build(t, root, r, sel, nil, Pair{"old.com", "new.org"})

	c := find(p, "/srv/app1/config.yml", 2)
	if c == nil || !c.Applicable || !strings.Contains(string(c.After), "198.51.100.7") {
		t.Fatalf("plain IP line not planned: %+v", c)
	}
	if find(p, "/srv/app1/config.yml", 1) != nil {
		t.Error("203.0.113.50 must not match 203.0.113.5")
	}
	if c := find(p, "/srv/app1/docker-compose.yml", 4); c == nil || !c.Applicable || !strings.Contains(string(c.After), "app.new.org") {
		t.Errorf("domain line: %+v", c)
	}
	if c := find(p, "/srv/app1/docker-compose.yml", 7); c == nil || c.Reason != "ip" {
		t.Errorf("extra_hosts line: %+v", c)
	}
	if find(p, "/srv/app1/docker-compose.yml", 8) != nil {
		t.Error("comments are skipped")
	}
	for _, f := range []string{"/srv/app1/blob.bin", "/srv/app1/pgdata/PG_VERSION", "/srv/app1/link.txt"} {
		if find(p, f, 1) != nil {
			t.Errorf("%s must not be reviewed", f)
		}
	}
	// Secret lines are never shown or applied.
	b, _ := json.Marshal(p)
	for _, bad := range []string{"hunter2canary", "CanaryTokenZZ", "CanaryPw", "DB_PASSWORD="} {
		if strings.Contains(string(b), bad) {
			t.Errorf("plan contains %q", bad)
		}
	}
	for _, line := range []int{2, 3} {
		c := find(p, "/srv/app1/.env", line)
		if c == nil || c.Applicable || c.Manual == "" {
			t.Errorf(".env line %d must be manual: %+v", line, c)
		}
	}
	if c := find(p, "/srv/app1/.env", 1); c == nil || !c.Applicable {
		t.Errorf("non-secret .env line should be planned: %+v", c)
	}
}

func TestBuildNeedsNewIP(t *testing.T) {
	root, r, sel := fixture(t)
	if _, err := Build(Options{Report: r, Selected: sel, Root: root}); err == nil || !strings.Contains(err.Error(), "--new-ipv4") {
		t.Errorf("a public IPv4 without a new one must be refused: %v", err)
	}
	if _, err := Build(Options{Report: r, Selected: sel, Root: root, NewIPv4: "nope"}); err == nil {
		t.Error("bad new IP accepted")
	}
	r.Host.Addresses = append(r.Host.Addresses, report.IfaceAddr{Family: "ipv6", Address: "2001:db8::1", Kind: "public"})
	p, err := Build(Options{Report: r, Selected: sel, Root: root, NewIPv4: "198.51.100.7"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(p.Notes, "\n"), "IPv6") {
		t.Error("missing new IPv6 must be noted")
	}
}

func TestApplyBackupDriftAndUndo(t *testing.T) {
	root, r, sel := fixture(t)
	p := build(t, root, r, sel, nil)
	applied := filepath.Join(t.TempDir(), "applied.json")
	cfg := filepath.Join(root, "srv/app1/config.yml")
	orig, _ := os.ReadFile(cfg)

	id := find(p, "/srv/app1/config.yml", 2).ID
	// Not applicable (secret) and unknown ids are refused.
	secretID := find(p, "/srv/app1/.env", 2).ID
	res, err := Apply(p, []string{id, secretID, "c999"}, nil, applied)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Applied) != 1 || res.Failed[secretID] == nil || res.Failed["c999"] == nil {
		t.Fatalf("%+v", res)
	}
	got, _ := os.ReadFile(cfg)
	if string(got) != "bind: 203.0.113.50\nserver: 198.51.100.7\n" {
		t.Errorf("file after apply: %q", got)
	}
	fi, _ := os.Stat(cfg)
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("mode changed: %v", fi.Mode().Perm())
	}
	bak, _ := os.ReadFile(cfg + ".hopover-bak")
	if string(bak) != string(orig) {
		t.Error("backup is not the original")
	}
	// The secret file is untouched.
	if b, _ := os.ReadFile(filepath.Join(root, "srv/app1/.env")); !strings.Contains(string(b), "CanaryPw") {
		t.Error(".env was modified")
	}
	// Undo restores the original exactly.
	done, errs := Undo(root, nil, applied)
	if len(errs) != 0 || len(done) != 1 {
		t.Fatalf("%v %v", done, errs)
	}
	if got, _ := os.ReadFile(cfg); string(got) != string(orig) {
		t.Errorf("undo: %q", got)
	}

	// Drift: the file changed after the plan was made.
	os.WriteFile(cfg, []byte("bind: 203.0.113.50\nserver: 203.0.113.5 # edited\n"), 0o644)
	res, _ = Apply(p, []string{id}, nil, applied)
	if len(res.Applied) != 0 || res.Failed[id] == nil || !strings.Contains(res.Failed[id].Error(), "changed since the plan") {
		t.Errorf("drift must refuse: %+v", res)
	}
	// Undo refuses to overwrite later edits.
	os.WriteFile(cfg, []byte("bind: 203.0.113.50\nserver: 203.0.113.5\n"), 0o644)
	res, _ = Apply(p, []string{id}, nil, applied)
	os.WriteFile(cfg, []byte("hand edited\n"), 0o644)
	if _, errs := Undo(root, nil, applied); len(errs) == 0 {
		t.Error("undo overwrote a later edit")
	}
	if b, _ := os.ReadFile(cfg); string(b) != "hand edited\n" {
		t.Error("later edit lost")
	}
}

func TestApplyRefusesSymlinkAndEscape(t *testing.T) {
	root, r, sel := fixture(t)
	p := build(t, root, r, sel, nil)
	c := find(p, "/srv/app1/config.yml", 2)
	cfg := filepath.Join(root, "srv/app1/config.yml")
	os.Remove(cfg)
	target := filepath.Join(t.TempDir(), "outside")
	os.WriteFile(target, []byte("bind: 203.0.113.50\nserver: 203.0.113.5\n"), 0o644)
	os.Symlink(target, cfg)
	res, _ := Apply(p, []string{c.ID}, nil, filepath.Join(t.TempDir(), "a.json"))
	if len(res.Applied) != 0 {
		t.Error("followed a symlink")
	}
	if b, _ := os.ReadFile(target); !strings.Contains(string(b), "203.0.113.5\n") {
		t.Error("file behind the symlink was changed")
	}
}

// ---- Nginx Proxy Manager --------------------------------------------------------

type fakeNPM struct {
	hosts map[string][]map[string]any
	puts  int
}

func newFake() *fakeNPM {
	return &fakeNPM{hosts: map[string][]map[string]any{
		"proxy-host": {
			{"id": 1.0, "domain_names": []any{"app.old.com"}, "forward_host": "203.0.113.5", "forward_port": 8080.0, "certificate_id": 0.0},
			{"id": 2.0, "domain_names": []any{"secure.old.com"}, "forward_host": "web", "certificate_id": 7.0},
			{"id": 3.0, "domain_names": []any{"other.example.net"}, "forward_host": "web", "certificate_id": 0.0},
		},
		"redirection-host": {{"id": 4.0, "domain_names": []any{"go.old.com"}, "forward_domain_name": "app.old.com", "certificate_id": 0.0}},
		"stream":           {{"id": 5.0, "incoming_port": 2222.0, "forwarding_host": "203.0.113.5"}},
	}}
}
func (f *fakeNPM) List(k string) ([]map[string]any, error) { return f.hosts[k], nil }
func (f *fakeNPM) Get(k string, id int) (map[string]any, error) {
	for _, h := range f.hosts[k] {
		if int(h["id"].(float64)) == id {
			cp := map[string]any{}
			for a, b := range h {
				cp[a] = b
			}
			return cp, nil
		}
	}
	return nil, os.ErrNotExist
}
func (f *fakeNPM) Patch(k string, id int, fields map[string]any) error {
	f.puts++
	for _, h := range f.hosts[k] {
		if int(h["id"].(float64)) == id {
			for a, b := range fields {
				h[a] = normalize(b)
			}
		}
	}
	return nil
}

func TestNPMPlanApplyUndo(t *testing.T) {
	root, r, sel := fixture(t)
	api := newFake()
	p := build(t, root, r, sel, api, Pair{"old.com", "new.org"})
	var npm []Change
	for _, c := range p.Changes {
		if c.Kind == "npm" {
			npm = append(npm, c)
		}
	}
	by := map[string]Change{}
	for _, c := range npm {
		by[c.NPMKind+"/"+string(rune('0'+c.NPMID))+"/"+c.Field] = c
	}
	if c := by["proxy-host/1/forward_host"]; !c.Applicable {
		t.Errorf("forward_host: %+v", c)
	}
	if c := by["proxy-host/1/domain_names"]; !c.Applicable {
		t.Errorf("domain without a certificate must be applicable: %+v", c)
	}
	if c := by["proxy-host/2/domain_names"]; c.Applicable || !strings.Contains(c.Manual, "certificate") {
		t.Errorf("domain with a certificate must be manual: %+v", c)
	}
	if _, ok := by["proxy-host/3/domain_names"]; ok {
		t.Error("unrelated host planned")
	}
	if c := by["stream/5/forwarding_host"]; !c.Applicable {
		t.Errorf("stream: %+v", c)
	}
	if len(p.DNS) == 0 {
		t.Error("no DNS records listed")
	}

	applied := filepath.Join(t.TempDir(), "a.json")
	ids := []string{by["proxy-host/1/forward_host"].ID, by["proxy-host/1/domain_names"].ID, by["proxy-host/2/domain_names"].ID, by["stream/5/forwarding_host"].ID}
	res, err := Apply(p, ids, api, applied)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Applied) != 3 || res.Failed[by["proxy-host/2/domain_names"].ID] == nil {
		t.Fatalf("%+v", res)
	}
	if api.hosts["proxy-host"][0]["forward_host"] != "198.51.100.7" || api.hosts["stream"][0]["forwarding_host"] != "198.51.100.7" {
		t.Errorf("not applied: %v", api.hosts)
	}
	if api.hosts["proxy-host"][1]["domain_names"].([]any)[0] != "secure.old.com" {
		t.Error("host with a certificate was changed")
	}
	// Undo.
	done, errs := Undo(root, api, applied)
	if len(errs) != 0 || len(done) != 3 {
		t.Fatalf("%v %v", done, errs)
	}
	if api.hosts["proxy-host"][0]["forward_host"] != "203.0.113.5" {
		t.Error("undo did not restore")
	}
	// Drift: changed in NPM after planning.
	api.hosts["stream"][0]["forwarding_host"] = "someone-edited"
	res, _ = Apply(p, []string{by["stream/5/forwarding_host"].ID}, api, applied)
	if len(res.Applied) != 0 || res.Failed[by["stream/5/forwarding_host"].ID] == nil {
		t.Error("NPM drift must refuse")
	}
	// Without an API, NPM changes are refused, not skipped silently.
	res, _ = Apply(p, []string{by["stream/5/forwarding_host"].ID}, nil, applied)
	if res.Failed[by["stream/5/forwarding_host"].ID] == nil {
		t.Error("NPM change without API accepted")
	}
}

func TestNPMClient(t *testing.T) {
	var gotAuth, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
		switch {
		case rq.URL.Path == "/api/tokens":
			var b map[string]string
			json.NewDecoder(rq.Body).Decode(&b)
			if b["secret"] != "pw" {
				http.Error(w, `{"error":"echoed pw"}`, 401)
				return
			}
			w.Write([]byte(`{"token":"tok"}`))
		case rq.Method == "GET" && rq.URL.Path == "/api/nginx/proxy-hosts":
			gotAuth = rq.Header.Get("Authorization")
			w.Write([]byte(`[{"id":1,"domain_names":["a.old.com"]}]`))
		case rq.Method == "PUT":
			b := make([]byte, 200)
			n, _ := rq.Body.Read(b)
			gotBody = string(b[:n])
			w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	c, err := npmapi.New(srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Login("a@b", "wrong"); err == nil || strings.Contains(err.Error(), "echoed") {
		t.Errorf("login error must not echo the body: %v", err)
	}
	if err := c.Login("a@b", "pw"); err != nil {
		t.Fatal(err)
	}
	hs, err := c.List("proxy-host")
	if err != nil || len(hs) != 1 || gotAuth != "Bearer tok" {
		t.Fatalf("%v %v %q", hs, err, gotAuth)
	}
	if err := c.Patch("proxy-host", 1, map[string]any{"forward_host": "x"}); err != nil || gotBody != `{"forward_host":"x"}` {
		t.Errorf("%v %q", err, gotBody)
	}
	for _, bad := range []string{"http://example.com:81", "http://10.0.0.5:81", "ftp://127.0.0.1", "http://u:p@127.0.0.1:81", "127.0.0.1:81"} {
		if _, err := npmapi.New(bad, nil); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, ok := range []string{"http://127.0.0.1:81", "http://localhost:81", "http://[::1]:81"} {
		if _, err := npmapi.New(ok, nil); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
}

// Two apply runs on the same file used to leave two records; the first no longer matched the file,
// so Undo reported an error, kept the record, and failed again on every later try.
func TestApplyTwiceOnOneFileThenUndoRestoresTheOriginalInOneStep(t *testing.T) {
	root, r, sel := fixture(t)
	p := build(t, root, r, sel, nil, Pair{Old: "old.com", New: "new.com"})
	compose := filepath.Join(root, "srv/app1/docker-compose.yml")
	orig, _ := os.ReadFile(compose)
	applied := filepath.Join(t.TempDir(), "applied.json")
	var ids []string
	for _, c := range p.Changes {
		if c.File == "/srv/app1/docker-compose.yml" && c.Applicable {
			ids = append(ids, c.ID)
		}
	}
	if len(ids) < 2 {
		t.Fatalf("the fixture needs two applicable changes in one file, got %v", ids)
	}
	for _, id := range ids {
		if res, err := Apply(p, []string{id}, nil, applied); err != nil || len(res.Applied) != 1 {
			t.Fatalf("apply %s: %+v %v", id, res, err)
		}
	}
	rec, _ := loadApplied(applied)
	if len(rec.Files) != 1 || len(rec.Files[0].ChangeIDs) != len(ids) {
		t.Fatalf("one entry per file with every change id: %+v", rec.Files)
	}
	done, errs := Undo(root, nil, applied)
	if len(errs) != 0 || len(done) != len(ids) {
		t.Fatalf("undo: %v %v", done, errs)
	}
	if got, _ := os.ReadFile(compose); string(got) != string(orig) {
		t.Errorf("not the original after undo:\n%s", got)
	}
	if _, err := os.Stat(applied); err == nil {
		t.Error("the record is still there after a complete undo")
	}
}

// A backup left over from an earlier round must not be taken for the original of the file as it is
// now: undo would write old content over newer content.
func TestStaleBackupIsSetAsideNotTrusted(t *testing.T) {
	root, r, sel := fixture(t)
	p := build(t, root, r, sel, nil)
	cfg := filepath.Join(root, "srv/app1/config.yml")
	os.WriteFile(cfg+".hopover-bak", []byte("STALE ORIGINAL FROM AN EARLIER ROUND\n"), 0o644)
	current, _ := os.ReadFile(cfg)
	applied := filepath.Join(t.TempDir(), "applied.json")
	id := find(p, "/srv/app1/config.yml", 2).ID
	if res, err := Apply(p, []string{id}, nil, applied); err != nil || len(res.Applied) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if b, _ := os.ReadFile(cfg + ".hopover-bak"); string(b) != string(current) {
		t.Errorf("the backup is not the file as it was before this apply: %q", b)
	}
	if m, _ := filepath.Glob(cfg + ".hopover-bak.stale-*"); len(m) != 1 {
		t.Errorf("the old backup must be kept aside, not deleted: %v", m)
	}
	if _, errs := Undo(root, nil, applied); len(errs) != 0 {
		t.Fatal(errs)
	}
	if got, _ := os.ReadFile(cfg); string(got) != string(current) {
		t.Errorf("undo wrote the wrong content: %q", got)
	}
	if _, err := os.Stat(cfg + ".hopover-bak"); err == nil {
		t.Error("a restored file's backup must be removed, or it becomes the next stale backup")
	}
}

// Ids are positions in a plan. A rebuilt plan used to renumber, so the page showed new, unapplied
// changes as "Applied" because their ids matched the old applied record.
func TestRebuiltPlanNeverReusesAnAppliedId(t *testing.T) {
	root, r, sel := fixture(t)
	p := build(t, root, r, sel, nil)
	applied := filepath.Join(t.TempDir(), "applied.json")
	id := find(p, "/srv/app1/config.yml", 2).ID
	if res, err := Apply(p, []string{id}, nil, applied); err != nil || len(res.Applied) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	p2, err := Build(Options{Report: r, Selected: sel, Root: root, NewIPv4: "198.51.100.7", FirstID: NextID(applied)})
	if err != nil {
		t.Fatal(err)
	}
	if len(p2.Changes) == 0 {
		t.Fatal("the rest of the plan is missing")
	}
	in := map[string]bool{}
	for _, a := range AppliedIDs(applied) {
		in[a] = true
	}
	for _, c := range p2.Changes {
		if in[c.ID] {
			t.Errorf("change %s in the new plan has the id of an applied change", c.ID)
		}
	}
	if NextID(filepath.Join(t.TempDir(), "none.json")) != 1 {
		t.Error("with nothing applied the numbering starts at 1")
	}
}
