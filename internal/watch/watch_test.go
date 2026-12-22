package watch

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func state(t *testing.T) (string, *Server) {
	t.Helper()
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "logs"), 0o700)
	os.MkdirAll(filepath.Join(d, "done"), 0o700)
	w := func(n, b string) { os.WriteFile(filepath.Join(d, n), []byte(b), 0o600) }
	w("steps.tsv", "preflight\tprepare\tchecks\ncopy-first\tcopy\tfirst copy\ncut-stop-apps\tcutover\tstop apps\nstart-p1\tstart\tstart app\nverify\tverify\tverification\n")
	w("events.log", strings.Join([]string{
		"2026-01-01T10:00:00Z\tstart\tpreflight\tchecks",
		"2026-01-01T10:00:05Z\tdone\tpreflight\t",
		"2026-01-01T10:01:00Z\tstart\tcopy-first\tfirst copy",
		"2026-01-01T10:01:01Z\tnote\tcopy-first\tcopying /srv/app1",
		"2026-01-01T10:02:00Z\tfail\tcopy-first\texit 12",
		"2026-01-01T10:03:00Z\tstart\tcopy-first\tfirst copy",
		"2026-01-01T10:03:01Z\tnote\tcopy-first\tcopying /srv/app2",
		"garbage line",
		"2026-01-01T10:03:02Z\tstart\tnot-in-manifest\tx",
	}, "\n")+"\n")
	os.WriteFile(filepath.Join(d, "done", "preflight"), []byte("x"), 0o600)
	logf := filepath.Join(d, "main.log")
	os.WriteFile(logf, []byte("10:00:00 start  preflight: checks\n10:00:01 DB_PASSWORD=hunter2canary leaked\n"), 0o600)
	w("pairing.json", fmt.Sprintf(`{"old_sudo":0,"log":%q}`, logf))
	s, err := New(d)
	if err != nil {
		t.Fatal(err)
	}
	return d, s
}

func stepMap(p Progress) map[string]Step {
	m := map[string]Step{}
	for _, s := range p.Steps {
		m[s.ID] = s
	}
	return m
}

func TestStatuses(t *testing.T) {
	d, s := state(t)
	// No live process: a step that never finished is "interrupted".
	p := s.Progress()
	m := stepMap(p)
	if m["preflight"].Status != "done" || m["copy-first"].Status != "interrupted" || m["cut-stop-apps"].Status != "pending" {
		t.Errorf("statuses: %+v", m)
	}
	if p.Done != 1 || p.Total != 5 || p.Running {
		t.Errorf("done %d total %d running %v", p.Done, p.Total, p.Running)
	}
	// A live process makes it "running", with its latest note.
	sl := exec.Command("sleep", "30")
	sl.Start()
	defer sl.Process.Kill()
	os.WriteFile(filepath.Join(d, "run.pid"), []byte(fmt.Sprint(sl.Process.Pid)), 0o600)
	p = s.Progress()
	m = stepMap(p)
	if !p.Running || m["copy-first"].Status != "running" || m["copy-first"].Note != "copying /srv/app2" {
		t.Errorf("running: %+v", m["copy-first"])
	}
	// Failure is shown with its reason.
	os.WriteFile(filepath.Join(d, "events.log"), []byte("2026-01-01T10:00:00Z\tstart\tcopy-first\tx\n2026-01-01T10:00:09Z\tfail\tcopy-first\texit 12\n"), 0o600)
	m = stepMap(s.Progress())
	if m["copy-first"].Status != "failed" || m["copy-first"].Detail != "exit 12" {
		t.Errorf("failed: %+v", m["copy-first"])
	}
}

func TestTransferParsed(t *testing.T) {
	d, s := state(t)
	sl := exec.Command("sleep", "30")
	sl.Start()
	defer sl.Process.Kill()
	os.WriteFile(filepath.Join(d, "run.pid"), []byte(fmt.Sprint(sl.Process.Pid)), 0o600)
	os.WriteFile(filepath.Join(d, "logs/rsync.log"), []byte("old noise\n      1,234,567  12%   10.50MB/s    0:01:30\r  98,765,432  45%   12.01MB/s    0:00:20\r"), 0o600)
	p := s.Progress()
	if p.Transfer == nil || p.Transfer.Percent != 45 || p.Transfer.Rate != "12.01MB/s" || p.Transfer.ETA != "0:00:20" || p.Transfer.Bytes != "98,765,432" {
		t.Errorf("transfer: %+v", p.Transfer)
	}
}

func TestLogIsScrubbedAndSymlinksRefused(t *testing.T) {
	d, s := state(t)
	b, _ := json.Marshal(s.Progress())
	if strings.Contains(string(b), "hunter2canary") {
		t.Error("a secret in the log reached the page")
	}
	// events.log and the log file as symlinks to something secret.
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte("2026-01-01T10:00:00Z\tstart\tpreflight\tTOPSECRETVALUE\n"), 0o600)
	for _, n := range []string{"events.log", "main.log"} {
		os.Remove(filepath.Join(d, n))
		os.Symlink(secret, filepath.Join(d, n))
	}
	b, _ = json.Marshal(s.Progress())
	if strings.Contains(string(b), "TOPSECRETVALUE") {
		t.Error("followed a symlink")
	}
}

func fakeSSH(t *testing.T, d, body string) string {
	t.Helper()
	calls := filepath.Join(d, "calls")
	w := filepath.Join(d, "ssh-old")
	os.WriteFile(w, []byte("#!/bin/sh\necho \"$@\" >>"+calls+"\n"+body+"\n"), 0o700)
	return calls
}

func TestOldServerPairing(t *testing.T) {
	d, s := state(t)
	calls := fakeSSH(t, d, `printf 'web running\ndb exited\nbad;name running\nweird\n'`)
	p := s.Progress()
	if !p.Old.Reachable || len(p.Old.Containers) != 2 || p.Old.Containers[0] != (Container{"web", "running"}) {
		t.Fatalf("old: %+v", p.Old)
	}
	// The only command is the fixed read-only one, and results are cached.
	s.Progress()
	b, _ := os.ReadFile(calls)
	if strings.TrimSpace(string(b)) != listContainers {
		t.Errorf("remote commands: %q", b)
	}
	// With sudo.
	d2, s2 := state(t)
	os.WriteFile(filepath.Join(d2, "pairing.json"), []byte(`{"old_sudo":1}`), 0o600)
	calls2 := fakeSSH(t, d2, "true")
	s2.Progress()
	b, _ = os.ReadFile(calls2)
	if strings.TrimSpace(string(b)) != "sudo -n "+listContainers {
		t.Errorf("sudo command: %q", b)
	}
	// An unreachable server is reported without its output.
	d3, s3 := state(t)
	fakeSSH(t, d3, "echo SECRETERR >&2; exit 255")
	o := s3.Progress().Old
	if o.Reachable || o.Error == "" || strings.Contains(o.Error, "SECRETERR") {
		t.Errorf("unreachable: %+v", o)
	}
	// A writable wrapper is not run.
	d4, s4 := state(t)
	fakeSSH(t, d4, "echo 'x running'")
	os.Chmod(filepath.Join(d4, "ssh-old"), 0o777)
	if o := s4.Progress().Old; o.Reachable {
		t.Errorf("a world-writable wrapper was run: %+v", o)
	}
	// Not paired yet.
	_, s5 := state(t)
	if o := s5.Progress().Old; o.Reachable || !strings.Contains(o.Error, "Not connected yet") {
		t.Errorf("unpaired: %+v", o)
	}
}

func do(s *Server, method, path, host string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.Host = host
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestNewNeedsDirectory(t *testing.T) {
	if _, err := New(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("missing state dir accepted")
	}
	f := filepath.Join(t.TempDir(), "file")
	os.WriteFile(f, nil, 0o600)
	if _, err := New(f); err == nil {
		t.Error("a file accepted as state dir")
	}
	_ = http.StatusOK
}

func TestRollbackResetsStepsInTheEventLog(t *testing.T) {
	d, s := state(t)
	ev := "2026-01-01T10:00:00Z\tstart\tverify\tv\n2026-01-01T10:00:09Z\tdone\tverify\t\n2026-01-01T10:01:00Z\tstart\tcut-stop-apps\tx\n2026-01-01T10:01:05Z\tdone\tcut-stop-apps\t\n"
	os.WriteFile(filepath.Join(d, "events.log"), []byte(ev), 0o600)
	if p := s.Progress(); !p.Verified {
		t.Fatal("setup: verified")
	}
	os.WriteFile(filepath.Join(d, "events.log"), []byte(ev+"2026-01-01T11:00:00Z\treset\tverify\t\n2026-01-01T11:00:00Z\treset\tcut-stop-apps\t\n"), 0o600)
	p := s.Progress()
	m := stepMap(p)
	if p.Verified || p.Downtime != nil || m["verify"].Status != "pending" || m["cut-stop-apps"].Status != "pending" {
		t.Errorf("after a rollback: %+v %+v", p.Verified, m)
	}
}

// While the script waits for an approval no step is running, and the last rsync line in the log is
// old news: the page must not show "Copying now 0%" then.
func TestNoTransferWhileWaitingForAnApproval(t *testing.T) {
	d, s := state(t)
	sl := exec.Command("sleep", "30")
	sl.Start()
	defer sl.Process.Kill()
	os.WriteFile(filepath.Join(d, "run.pid"), []byte(fmt.Sprint(sl.Process.Pid)), 0o600)
	os.WriteFile(filepath.Join(d, "logs/rsync.log"), []byte("  98,765,432  45%   12.01MB/s    0:00:20\r"), 0o600)
	os.WriteFile(filepath.Join(d, "events.log"), []byte("2026-01-01T10:00:00Z\tstart\tcopy-first\tx\n2026-01-01T10:00:09Z\tdone\tcopy-first\n"), 0o600)
	if p := s.Progress(); !p.Running || p.Transfer != nil {
		t.Errorf("running %v, transfer %+v", p.Running, p.Transfer)
	}
}

func TestPlanManualWorkAndChecksReachThePage(t *testing.T) {
	d, s := state(t)
	w := func(n, b string) { os.WriteFile(filepath.Join(d, n), []byte(b), 0o600) }
	if p := s.Progress(); p.Plan != nil || len(p.Manual) != 0 || p.JobsEnabled {
		t.Errorf("an older script has no plan: %+v", p.Plan)
	}
	w("plan.tsv", "stop\tapp-web-1\ndump\tapp-db-1\nstart\tapp/web\nwarning\tcareful\nmanual\trecreate redis, DB_PASSWORD=hunter2canary\nodd line\n")
	w("manual-disable", "@reboot x\n")
	w("checks.tsv", "ok\tapp/web is running\nskip\tSQLite: no sqlite3\nevil\tx\n")
	w("jobs-enabled", "")
	p := s.Progress()
	if p.Plan == nil || len(p.Plan.Stop) != 1 || len(p.Plan.Dump) != 1 || p.Plan.Start[0] != "app/web" || p.Plan.Warning != "careful" || len(p.Manual) != 2 || !p.JobsEnabled {
		t.Errorf("plan %+v manual %q", p.Plan, p.Manual)
	}
	if strings.Contains(strings.Join(p.Manual, " "), "hunter2") {
		t.Error("secret on the page")
	}
	if len(p.Checks) != 0 {
		t.Error("results of a verification that is not the current one must not be shown")
	}
	w("events.log", "2026-01-01T10:00:00Z\tstart\tverify\t\n2026-01-01T10:00:01Z\tfail\tverify\tno\n")
	if p = s.Progress(); len(p.Checks) != 2 || p.Checks[1].Result != "skip" || p.Verified {
		t.Errorf("checks %+v verified %v", p.Checks, p.Verified)
	}
}
