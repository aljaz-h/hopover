package scan

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aljaz-h/hopover/internal/host"
	"github.com/aljaz-h/hopover/internal/render"
	"github.com/aljaz-h/hopover/internal/report"
)

var update = flag.Bool("update", false, "rewrite golden files")

func runFixture(t *testing.T, logs *bytes.Buffer) (*report.Report, *fakeRunner, string) {
	t.Helper()
	root := newFixture(t)
	fr := &fakeRunner{t: t}
	o := liveOpts(t, root, fr)
	if logs != nil {
		o.Logf = func(f string, a ...any) { logs.WriteString(f + "\n") }
	}
	r, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	return r, fr, root
}

// golden-normalise: remove what depends on the machine running the test.
func normalizeForGolden(r *report.Report) {
	r.Scan.Root = "<fixture>"
	zero := func(o []report.Owner) {
		for i := range o {
			o[i].UID, o[i].GID = 0, 0
		}
	}
	for i := range r.ComposeProjects {
		for j := range r.ComposeProjects[i].Services {
			for k := range r.ComposeProjects[i].Services[j].Mounts {
				zero(r.ComposeProjects[i].Services[j].Mounts[k].Owners)
			}
		}
	}
	for i := range r.UnmanagedContainers {
		for k := range r.UnmanagedContainers[i].Mounts {
			zero(r.UnmanagedContainers[i].Mounts[k].Owners)
		}
	}
	for i := range r.Volumes {
		zero(r.Volumes[i].Owners)
	}
}

func compareGolden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("../../testdata/golden", name)
	if *update {
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("missing golden file (run: go test ./internal/scan -update): %v", err)
	}
	if !bytes.Equal(want, got) {
		os.WriteFile(filepath.Join(t.TempDir(), name), got, 0o644)
		t.Errorf("%s differs from golden; run `go test ./internal/scan -update` and review the diff in git", name)
	}
}

func TestGolden(t *testing.T) {
	r, _, _ := runFixture(t, nil)
	normalizeForGolden(r)
	b, _ := json.MarshalIndent(r, "", "  ")
	compareGolden(t, "report.json", append(b, '\n'))
	var sb strings.Builder
	render.Text(&sb, r, 0)
	compareGolden(t, "summary.txt", []byte(sb.String()))
}

func TestFacts(t *testing.T) {
	r, _, _ := runFixture(t, nil)

	// ---- host
	if r.Host.OS.ID != "ubuntu" || r.Host.Arch != "amd64" || r.Host.Hostname != "sample-vps" {
		t.Errorf("host = %+v", r.Host)
	}
	var v4, v6 []string
	for _, a := range r.Host.Addresses {
		if a.Family == "ipv4" {
			v4 = append(v4, a.Address+"/"+a.Kind)
		} else {
			v6 = append(v6, a.Address+"/"+a.Kind)
		}
	}
	if strings.Join(v4, ",") != "10.0.0.2/private,203.0.113.10/public" || strings.Join(v6, ",") != "2001:db8::10/public" {
		t.Errorf("addresses v4=%v v6=%v (docker0, loopback and link-local must be skipped)", v4, v6)
	}
	if len(r.Host.Ports) != 6 || len(r.Host.Disks) != 2 || r.Host.Disks[1].MountPoint != "/mnt/data disk" {
		t.Errorf("ports=%d disks=%+v", len(r.Host.Ports), r.Host.Disks)
	}
	if !r.Host.Docker.Available || r.Host.Docker.Version != "27.3.1" {
		t.Errorf("docker = %+v", r.Host.Docker)
	}

	// ---- compose projects
	proj := map[string]report.ComposeProject{}
	for _, p := range r.ComposeProjects {
		proj[p.Name] = p
	}
	app1, stopped, whoami := proj["app1"], proj["stopped"], proj["whoami"]
	if app1.State != "running" || stopped.State != "stopped" || len(r.ComposeProjects) != 3 {
		t.Fatalf("projects: %+v", r.ComposeProjects)
	}
	roles := map[string]string{}
	for _, f := range app1.Files {
		roles[filepath.Base(f.Path)] = f.Role
	}
	if roles["docker-compose.yml"] != "base" || roles["docker-compose.override.yml"] != "override" || roles["docker-compose.prod.yml"] != "variant" {
		t.Errorf("file roles = %v", roles)
	}
	if got := strings.Join(app1.StartOrder, ","); got != "db,worker,web" {
		t.Errorf("start order = %s", got)
	}
	if len(app1.EnvFiles) != 1 || strings.Join(app1.EnvFiles[0].Keys, ",") != "API_KEY,DATA_DIR,DB_PASSWORD,TAG" || strings.Join(app1.EnvFiles[0].SecretKeys, ",") != "API_KEY,DB_PASSWORD" {
		t.Errorf("env files = %+v", app1.EnvFiles)
	}
	svc := map[string]report.Service{}
	for _, s := range app1.Services {
		svc[s.Name] = s
	}
	if w := svc["web"]; w.Image.ID == "" || !w.Image.Pinned || w.Image.Source != "registry" || len(w.Image.Digests) != 1 || w.Image.Version != "1.2.3" {
		t.Errorf("web image = %+v", w.Image)
	}
	if len(svc["web"].Mounts) != 2 || svc["web"].Mounts[1].Target != "/app/data" || svc["web"].Mounts[1].Owners[0].Count < 2 {
		t.Errorf("web mounts = %+v", svc["web"].Mounts)
	}
	wk := svc["worker"].Image
	if wk.Source != "local-build" || wk.Build == nil || wk.Build.GitBranch != "main" || wk.Build.GitCommit != "0123456789abcdef0123456789abcdef01234567" ||
		!strings.Contains(wk.Build.Note, "Uncommitted changes cannot be ruled out") {
		t.Errorf("worker image = %+v build=%+v", wk, wk.Build)
	}
	if !hasAttention(r, "images", "app1/worker", "uncommitted") {
		t.Error("no warning about the locally built image")
	}
	if len(stopped.Networks) != 1 || !stopped.Networks[0].External || !stopped.Networks[0].Exists {
		t.Errorf("stopped networks = %+v", stopped.Networks)
	}
	cache := stopped.Services[0]
	if cache.Image.Ref != "redis:7" || !cache.Image.Pinned || len(cache.Image.Digests) == 0 || len(cache.Mounts) != 2 || cache.Mounts[0].Volume != "stopped_data" {
		t.Errorf("stopped service = %+v", cache)
	}
	if whoami.ManagedBy != "portainer" || len(whoami.Services) != 1 || whoami.Files[0].Error != "" || whoami.Services[0].Image.Ref != "traefik/whoami:v1.10" {
		t.Errorf("portainer project = %+v", whoami)
	}

	// ---- unmanaged
	origin := map[string]string{}
	for _, u := range r.UnmanagedContainers {
		origin[u.Name] = u.Origin
		if !u.NeedsAttention {
			t.Errorf("%s not flagged", u.Name)
		}
	}
	want := map[string]string{"legacy-redis": "docker-run", "npm": "docker-run", "portainer": "portainer-server", "portainer-made": "portainer"}
	for k, v := range want {
		if origin[k] != v {
			t.Errorf("origin[%s] = %q, want %q", k, origin[k], v)
		}
	}

	// ---- volumes: orphans
	vol := map[string]report.Volume{}
	for _, v := range r.Volumes {
		vol[v.Name] = v
	}
	if vol["oldproj_cache"].Status != "orphaned" || vol["app1_pgdata"].Status != "in-use" || vol["stopped_data"].Status != "declared-stopped-project" {
		t.Errorf("volume statuses: %+v", vol)
	}
	anon := 0
	for _, v := range r.Volumes {
		if v.Anonymous && v.Status == "orphaned" {
			anon++
		}
	}
	if anon != 1 {
		t.Errorf("anonymous orphans = %d", anon)
	}
	if vol["app1_pgdata"].Owners[0].Count < 1 || !vol["app1_pgdata"].SizeKnown {
		t.Errorf("volume owners/size = %+v", vol["app1_pgdata"])
	}

	// ---- databases
	if len(r.Databases.Postgres) != 1 || r.Databases.Postgres[0].Version != "16" || r.Databases.Postgres[0].Migration != "dump-restore" {
		t.Errorf("postgres = %+v", r.Databases.Postgres)
	}
	sq := map[string]report.SQLite{}
	for _, s := range r.Databases.SQLite {
		sq[s.Path] = s
	}
	if len(sq) != 3 {
		t.Errorf("sqlite found by header: %v (fake.db and notes.db must be rejected)", keys(sq))
	}
	app := sq["/srv/app1/data/app.db"]
	if !app.WALMode || len(app.Related) != 2 || app.Related[0].Kind != "wal" || app.Related[1].Kind != "shm" || app.Owner == nil || app.Owner.Service != "web" ||
		app.Owner.ContainerPath != "/app/data/app.db" || !app.AppRunning || app.PageSize != 4096 || app.Migration != "copy-after-stop" {
		t.Errorf("app.db = %+v owner=%+v", app, app.Owner)
	}
	if sq["/srv/misc/host-app.sqlite3"].Owner != nil {
		t.Error("host-app.sqlite3 should have no container owner")
	}

	// ---- NPM
	if len(r.NginxProxyManager) != 1 {
		t.Fatalf("npm = %+v", r.NginxProxyManager)
	}
	n := r.NginxProxyManager[0]
	if n.Version != "2.11.3" || n.DBType != "sqlite" || n.DBPath != "/srv/npm/data/database.sqlite" || n.ProxyHostFiles != 2 || n.Certificates != 2 ||
		n.DataPath != "/srv/npm/data" || n.LetsEncrypt != "/srv/npm/letsencrypt" || n.Image.ID == "" || n.AdminPort == "" {
		t.Errorf("npm = %+v", n)
	}

	// ---- jobs
	if r.Scan.StockJobsSkip != 4 {
		t.Errorf("stock jobs ignored = %d, want 4", r.Scan.StockJobsSkip)
	}
	jobs := map[string]report.Job{}
	for _, j := range r.Jobs {
		jobs[j.ID] = j
	}
	if len(jobs) != 6 {
		t.Errorf("jobs: %v", keys(jobs))
	}
	bdb := jobs["job:cron:/etc/cron.d/backup-db:4"]
	if bdb.Owner != "root" || strings.Join(bdb.Tools, ",") != "docker,gzip,pg_dump,rclone" || len(bdb.Credentials) != 1 || bdb.Credentials[0].Kind != "rclone-config" ||
		len(bdb.SecretRefs) != 1 || bdb.SecretRefs[0].Name != "PGPASSWORD" || strings.Join(bdb.Missing, ",") != "command rclone" {
		t.Errorf("backup-db job = %+v", bdb)
	}
	if tm := jobs["job:systemd:weekly-sync.timer"]; !tm.Enabled || tm.Schedule != "OnCalendar=Sun 02:00" || !strings.Contains(tm.Command, "rsync") {
		t.Errorf("timer = %+v", tm)
	}

	// ---- backups
	bk := map[string]report.Backup{}
	for _, b := range r.Backups {
		bk[b.ID] = b
	}
	conf := func(id string) string { return bk[id].Confidence }
	checks := map[string]string{
		"backup:job:job:cron:/etc/cron.d/backup-db:4":           "high",   // pg_dump, scheduled
		"backup:job:job:cron:/etc/cron.daily/site-snapshot":     "high",   // tar + backup-like name + dated, scheduled
		"backup:job:job:systemd:weekly-sync.timer":              "high",   // rsync + backup-like destination, scheduled
		"backup:job:job:cron:/var/spool/cron/crontabs/deploy:1": "low",    // tar alone is never high
		"backup:script:/opt/tools/pg-backup-all.sh":             "medium", // not scheduled
		"backup:repo:/srv/restic-repo":                          "high",
		"backup:dumps:/srv/backups":                             "high",
		"backup:dumps:/srv/misc":                                "high", // written by a high-confidence job
	}
	for id, want := range checks {
		if conf(id) != want {
			t.Errorf("%s = %q, want %q (reasons %v)", id, conf(id), want, bk[id].Reasons)
		}
	}
	if _, ok := bk["backup:dumps:/var/backups"]; ok {
		t.Error("stock files in /var/backups must not be reported as a backup")
	}
	for _, b := range r.Backups {
		if len(b.Reasons) == 0 {
			t.Errorf("%s has no reasons", b.ID)
		}
	}
	if !hasAttention(r, "backups", "site-snapshot", "days old") {
		t.Error("stale backup output not flagged")
	}

	// ---- attention
	for _, area := range []string{"portainer", "unmanaged", "secrets", "disks"} {
		if !hasAttentionArea(r, area) {
			t.Errorf("no attention item for %q", area)
		}
	}
}

func TestEntropyRedactionAddsWarning(t *testing.T) {
	r, _, _ := runFixture(t, nil)
	web := r.ComposeProjects[0].Services
	for _, p := range r.ComposeProjects {
		if p.Name == "app1" {
			web = p.Services
		}
	}
	for _, s := range web {
		if s.Name == "web" {
			if s.Labels["org.example.checksum"] != "[REDACTED]" {
				t.Errorf("high-entropy label not redacted: %q", s.Labels["org.example.checksum"])
			}
			if s.Labels["org.example.contact"] != "ops@example.com" {
				t.Errorf("harmless label changed: %q", s.Labels["org.example.contact"])
			}
			if s.Image.ID == "" || !strings.HasPrefix(s.Image.ID, "sha256:") || len(s.Image.Digests[0]) < 64 {
				t.Errorf("image ID/digest must be exempt from redaction: %+v", s.Image)
			}
		}
	}
	if !hasAttention(r, "redaction", "org.example.checksum", "removed") {
		t.Error("redaction warning missing")
	}
	// safe fields untouched everywhere
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), `"id":"[REDACTED]"`) || strings.Contains(string(b), "git_commit\":\"[REDACTED]") {
		t.Error("an exempt field was redacted")
	}
}

func TestNoSecretsLeak(t *testing.T) {
	var logs bytes.Buffer
	r, _, _ := runFixture(t, &logs)
	js, _ := json.Marshal(r)
	var txt strings.Builder
	render.Text(&txt, r, 0)
	for _, c := range canaries {
		for name, out := range map[string]string{"json": string(js), "summary": txt.String(), "logs": logs.String()} {
			if strings.Contains(out, c) {
				t.Errorf("secret %q leaked into %s", c, name)
			}
		}
	}
}

func TestOnlyAllowlistedCommands(t *testing.T) {
	_, fr, _ := runFixture(t, nil)
	if len(fr.calls) == 0 {
		t.Fatal("no commands were run at all")
	}
	allowed := map[string]bool{}
	for _, l := range host.Allowed() {
		allowed[strings.Fields(l)[0]] = true
	}
	for _, c := range fr.calls {
		name := strings.Fields(c)[0]
		if !allowed[name] || name == "git" {
			t.Errorf("unexpected command %q", c)
		}
		for _, tok := range strings.Fields(c) {
			switch tok {
			case "rm", "stop", "kill", "rmi", "prune", "run", "exec", "cp", "pull", "start", "restart", "down", "create", "rename", "update", "push", "load", "import", "commit":
				t.Errorf("command looks mutating (%q): %q", tok, c)
			}
		}
	}
}

type panicRunner struct{ calls int }

func (p *panicRunner) Run(context.Context, host.Cmd) ([]byte, error) {
	p.calls++
	return nil, nil
}

func TestNonLiveRootRunsNoCommands(t *testing.T) {
	root := newFixture(t)
	pr := &panicRunner{}
	// No test hook: the scan must refuse to use the runner on its own.
	r, err := Run(context.Background(), Options{Root: root, Collect: liveOpts(t, root, nil).Collect, Runner: pr, Version: "test",
		Now: func() time.Time { return fixedNow }})
	if err != nil {
		t.Fatal(err)
	}
	if pr.calls != 0 {
		t.Fatalf("%d commands were run against a non-live root", pr.calls)
	}
	if r.Scan.Live {
		t.Error("scan.live must be false")
	}
	sections := map[string]bool{}
	for _, p := range r.Scan.Partial {
		sections[p.Section] = true
	}
	for _, s := range []string{"docker", "network", "sizes"} {
		if !sections[s] {
			t.Errorf("section %q not marked partial: %+v", s, r.Scan.Partial)
		}
	}
	// file-based collectors still work
	if len(r.ComposeProjects) < 2 || len(r.Databases.SQLite) == 0 || len(r.Jobs) == 0 {
		t.Errorf("file-based sections empty: projects=%d sqlite=%d jobs=%d", len(r.ComposeProjects), len(r.Databases.SQLite), len(r.Jobs))
	}
	for _, p := range r.ComposeProjects {
		if p.State != "stopped" {
			t.Errorf("without Docker every project is stopped, got %s", p.State)
		}
	}
}

func TestSymlinksOutOfRootAreNotFollowed(t *testing.T) {
	root := newFixture(t)
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "compose.yaml"), []byte("services:\n  leak:\n    image: leak:1\n"), 0o644)
	os.WriteFile(filepath.Join(outside, "leak.db"), sqliteBytes(false), 0o644)
	os.MkdirAll(filepath.Join(root, "srv/linked"), 0o755)
	if err := os.Symlink(outside, filepath.Join(root, "srv/linked/out")); err != nil {
		t.Fatal(err)
	}
	// a cron.d entry that is a symlink to a file outside the root
	os.WriteFile(filepath.Join(outside, "evil-cron"), []byte("* * * * * root /bin/true\n"), 0o644)
	os.Symlink(filepath.Join(outside, "evil-cron"), filepath.Join(root, "etc/cron.d/evil"))

	fr := &fakeRunner{t: t}
	r, err := Run(context.Background(), liveOpts(t, root, fr))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r)
	for _, s := range []string{"leak:1", "leak.db", "evil-cron", "/bin/true"} {
		if strings.Contains(string(b), s) {
			t.Errorf("content reached through a symlink leaked into the report: %q", s)
		}
	}
}

func hasAttention(r *report.Report, area, item, msg string) bool {
	for _, a := range r.Attention {
		if a.Area == area && strings.Contains(a.Item, item) && strings.Contains(a.Message, msg) {
			return true
		}
	}
	return false
}

func hasAttentionArea(r *report.Report, area string) bool {
	for _, a := range r.Attention {
		if a.Area == area {
			return true
		}
	}
	return false
}

func keys[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
