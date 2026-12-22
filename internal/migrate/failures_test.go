package migrate

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aljaz-h/hopover/internal/report"
)

func (h *harness) put(name, text string) {
	os.WriteFile(filepath.Join(h.dir, name), []byte(text), 0o600)
}
func (h *harness) drop(name string) { os.Remove(filepath.Join(h.dir, name)) }

// A dropped connection used to look like "the file is gone": the copied database was removed here,
// the check for it was skipped, and the run was still called verified.
func TestALostConnectionIsNotTakenForAMissingFile(t *testing.T) {
	t.Parallel()
	h := prepared(t)
	h.put("fail-ssh", "test -e '/srv/app1/data/app.db'")
	out, err := h.run("", "cutover", "--yes")
	if err == nil || !strings.Contains(out, "did not answer while looking at /srv/app1/data/app.db") {
		t.Errorf("err=%v\n%s", err, out)
	}
	for _, c := range h.callLog() { // -wal and -shm are really gone on the old server; the database is not
		if c == "rm -f -- /srv/app1/data/app.db" {
			t.Error("the copied database was deleted on the new server")
		}
	}
	if h.done("cut-final-sync") || h.verified() != 0 {
		t.Error("the final copy must not count as done")
	}
	h.drop("fail-ssh")
	if out, err := h.run("", "cutover", "--yes"); err != nil {
		t.Fatalf("resume: %v\n%s", err, out)
	}
}

func TestARestoreThatIsCutOffIsNotDone(t *testing.T) {
	t.Parallel()
	h := prepared(t)
	h.put("fail-psql", "")
	if out, err := h.run("", "cutover", "--yes"); err == nil || h.done("start-restore-pg1") || !strings.Contains(out, "PostgreSQL") {
		t.Errorf("a restore whose connection broke was accepted: %v\n%s", err, out)
	}
	h.drop("fail-psql")
	if out, err := h.run("", "cutover", "--yes"); err != nil {
		t.Fatalf("resume: %v\n%s", err, out)
	}
}

func TestRollbackRemembersWhatItCouldNotPutBack(t *testing.T) {
	t.Parallel()
	for _, what := range []string{"docker start 'app1-web-1'", "systemctl enable --now 'weekly-sync.timer'", "chmod 755"} {
		h := prepared(t)
		if out, err := h.run("", "cutover", "--yes"); err != nil {
			t.Fatalf("cutover: %v\n%s", err, out)
		}
		h.put("fail-ssh", what)
		out, err := h.run("", "rollback-old", "--yes")
		if err == nil || !strings.Contains(out, "not fully restored") || strings.Contains(out, "old server restored") {
			t.Errorf("%s failed, but: %v\n%s", what, err, out)
		}
		h.drop("fail-ssh")
		n := len(h.callLog())
		if out, err := h.run("", "rollback-old", "--yes"); err != nil {
			t.Fatalf("second rollback: %v\n%s", err, out)
		}
		if index(h.callLog(), what, n) < 0 {
			t.Errorf("the second rollback did not repeat %s", what)
		}
	}
}

// Stopping can succeed on the old server while the answer is lost: rollback must know about it.
func TestAStoppedContainerIsRecordedEvenIfTheAnswerIsLost(t *testing.T) {
	t.Parallel()
	h := prepared(t)
	h.put("fail-ssh", "docker stop -t 30 'app1-web-1'")
	if out, err := h.run("", "cutover", "--yes"); err == nil {
		t.Fatalf("expected a failure:\n%s", out)
	}
	h.drop("fail-ssh")
	if out, err := h.run("", "rollback-old", "--yes"); err != nil {
		t.Fatalf("rollback: %v\n%s", err, out)
	}
	if index(h.callLog(), "docker start 'app1-web-1'", 0) < 0 {
		t.Error("rollback did not start it again")
	}
}

// A job may only be changed after its original state is safely saved here.
func TestAJobIsNotDisabledWhenItsStateCouldNotBeSaved(t *testing.T) {
	t.Parallel()
	for save, change := range map[string]string{"cat '/etc/cron.d/backup-db'": "hopover-disabled", "stat -c": "chmod a-x", "is-enabled": "systemctl disable"} {
		h := prepared(t)
		h.put("fail-ssh", save)
		if out, err := h.run("", "cutover", "--yes"); err == nil || !strings.Contains(out, "could not save the original state") {
			t.Errorf("%s: %v\n%s", save, err, out)
		}
		calls := h.callLog()
		if i := index(calls, save, 0); index(calls, change, i) >= 0 && save != "cat '/etc/cron.d/backup-db'" {
			t.Errorf("%s ran although the state was not saved", change)
		}
		if index(calls, "docker stop", 0) >= 0 {
			t.Error("the cutover went on")
		}
	}
}

func TestStartNeedsAFinishedFinalCopy(t *testing.T) {
	t.Parallel()
	h := prepared(t)
	if out, err := h.run("", "start", "--yes"); err == nil || !strings.Contains(out, "Run: cutover") {
		t.Errorf("start before the cutover would run two live copies: %v\n%s", err, out)
	}
	if index(h.callLog(), " up -d", 0) >= 0 {
		t.Error("something was started")
	}
}

// Runs the real rsync: the "old server" is a folder.
func TestTheFinalCopyKeepsWhatWasOnTheNewServerBefore(t *testing.T) {
	t.Parallel()
	real, err := exec.LookPath("rsync")
	if err != nil {
		t.Skip("no rsync")
	}
	d := t.TempDir()
	w := func(p, s string) {
		p = filepath.Join(d, p)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(s), 0o600)
	}
	w("runtime.sh", runtime)
	w("bin/rsync", `#!/bin/bash
echo "$*" >>"$D/calls"
src="${@: -2:1}"; dst="${@: -1}"; a=()
[ -n "$LOG_ONLY" ] && exit 0
for x in "${@:1:$#-3}"; do case "$x" in -e|"$HOPOVER_STATE"/ssh) ;; *) a+=("$x");; esac; done
exec `+real+` "${a[@]}" -- "$D/old${src#*:}" "$dst"
`)
	os.Chmod(filepath.Join(d, "bin/rsync"), 0o755)
	for _, p := range []string{"was-here", "new"} {
		w("old"+d+"/"+p+"/app.db", "final")
	}
	w("was-here/mine.txt", "keep me")
	w("was-here/sub/mine.txt", "keep me")
	w("was-here/app.db", "first copy")
	w("was-here/app.db-wal", "stale")
	os.MkdirAll(filepath.Join(d, "empty"), 0o755)
	cmd := exec.Command("bash", "-c", `set -Eeuo pipefail
OLD_SUDO=0 OLD_USER=root OLD_HOST=old; . "$D/runtime.sh"; mkdir -p "$STATE/logs"
note_existing "$D/was-here"; note_existing "$D/new"; note_existing "$D/empty"
mkdir -p "$D/new"; echo stale >"$D/new/deleted-on-old"
old_is() { [ "$1" = -d ]; }
FINAL=1 copy_from_old "$D/was-here"; FINAL=1 copy_from_old "$D/new"
LOG_ONLY=1; export LOG_ONLY; mkdir() { :; }; copy_from_old /home/deploy; copy_from_old /home/deploy/app
cat "$STATE/pre-existing"`)
	cmd.Env = []string{"D=" + d, "PATH=" + d + "/bin:/usr/bin:/bin", "HOPOVER_STATE=" + d + "/state", "HOPOVER_LOG=" + d + "/log"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for p, want := range map[string]string{"was-here/mine.txt": "keep me", "was-here/sub/mine.txt": "keep me", "was-here/app.db": "final", "was-here/app.db-wal": "", "new/app.db": "final", "new/deleted-on-old": ""} {
		if b, _ := os.ReadFile(filepath.Join(d, p)); string(b) != want {
			t.Errorf("%s = %q, want %q\n%s", p, b, want, out)
		}
	}
	if !strings.HasSuffix(strings.TrimSpace(string(out)), d+"/was-here") {
		t.Errorf("only the folder with files counts as existing:\n%s", out)
	}
	calls, _ := os.ReadFile(filepath.Join(d, "calls"))
	for _, l := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
		if home := strings.HasSuffix(l, "/home/deploy/"); strings.Contains(l, "--exclude=/.ssh") != home {
			t.Errorf("login keys of a home folder: %s", l)
		}
	}
}

func TestSystemFilesAreNeverCopied(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"/etc/sudoers.d", "/etc/sudoers.d/x", "/etc/cron.d", "/etc/group", "/etc/hosts", "/etc/localtime", "/etc/systemd/system", "/etc/ld.so.preload",
		"/root/.ssh", "/home/deploy/.ssh", "/home/deploy/.ssh/authorized_keys", "/var/lib", "/var/lib/hopover", "/var/log", "/var/spool/cron/crontabs", "/usr/local/bin", "/mnt", "/tmp", "/lib64/x"} {
		if copyable(p) {
			t.Errorf("%s must not be copyable", p)
		}
	}
	for _, p := range []string{"/usr/local/bin/backup-db.sh", "/etc/letsencrypt", "/etc/nginx", "/mnt/data/app", "/var/www/site", "/var/lib/myapp", "/home/deploy", "/srv/app/.sshfoo"} {
		if !copyable(p) {
			t.Errorf("%s should be copyable", p)
		}
	}
}

// SQLite in a named volume was listed as "copy it by hand" although the volume is copied, and its
// check was missing.
func TestSqliteInACopiedVolumeIsHandled(t *testing.T) {
	t.Parallel()
	r := load(t)
	p := "/var/lib/docker/volumes/stopped_data/_data/x.db"
	r.Databases.SQLite = append(r.Databases.SQLite, report.SQLite{ID: "sqlite:" + p, Path: p})
	res := mk(t, r, append(append([]string{}, goldenSel...), "sqlite:"+p))
	if s := strings.Join(res.Manual, "\n"); strings.Contains(s, p) {
		t.Errorf("listed as manual work: %s", s)
	}
	if s := string(res.Script); !strings.Contains(s, "copy_maybe '"+p+"'") || !strings.Contains(s, "sqlite3 -readonly '"+p+"'") {
		t.Error("not checked, or stale side files not handled")
	}
}

func TestOnlyPortainerProjectsDoNotBlameTheScan(t *testing.T) {
	t.Parallel()
	res := mk(t, load(t), []string{"project:whoami"})
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "by hand") || strings.Contains(res.Warnings[0], "scan is wrong") {
		t.Errorf("%q", res.Warnings)
	}
}

// The new database is emptied before the restore, so a damaged dump must be noticed first.
func TestADamagedDumpIsNotRestored(t *testing.T) {
	t.Parallel()
	h := prepared(t)
	if out, err := h.run("", "cutover", "--yes"); err != nil {
		t.Fatalf("cutover: %v\n%s", err, out)
	}
	os.WriteFile(filepath.Join(h.state, "dumps", "pg1.sql"), nil, 0o600)
	if out, err := h.run("", "reset-step", "start-restore-pg1"); err != nil {
		t.Fatalf("reset-step: %v\n%s", err, out)
	}
	n := len(h.callLog())
	if out, err := h.run("", "start", "--yes"); err == nil || !strings.Contains(out, "missing or incomplete") {
		t.Errorf("%v\n%s", err, out)
	}
	if index(h.callLog(), "psql -q", n) >= 0 {
		t.Error("the database was touched")
	}
}
