package migrate

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The harness runs the generated script with fake ssh, rsync, docker, ... on
// PATH. Nothing real is contacted or changed: every fake only appends the
// command it was given to a call log.

type harness struct {
	t     *testing.T
	dir   string
	bin   string
	state string
	calls string
	sh    string
}

const fakeCommon = `#!/bin/bash
echo "$(basename "$0") $*" >>"$HARNESS_CALLS"
`

func newHarness(t *testing.T) *harness {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	if b, _ := os.ReadFile("/etc/os-release"); !regexp.MustCompile(`(?m)^ID=("?)(ubuntu|debian)`).Match(b) {
		t.Skip("the script's OS check needs Ubuntu or Debian")
	}
	h := &harness{t: t, dir: t.TempDir()}
	h.bin = filepath.Join(h.dir, "bin")
	h.state = filepath.Join(h.dir, "state")
	h.calls = filepath.Join(h.dir, "calls.log")
	os.MkdirAll(h.bin, 0o755)
	os.WriteFile(h.calls, nil, 0o600)
	w := func(name, body string) { os.WriteFile(filepath.Join(h.bin, name), []byte(body), 0o755) }

	w("id", "#!/bin/sh\necho 0\n")
	w("df", "#!/bin/sh\nprintf 'Filesystem 1-blocks Used Available Capacity Mounted\\nx 1 1 99999999999999 1%% /\\n'\n")
	for _, n := range []string{"apt-get", "systemctl", "ss", "install"} {
		w(n, fakeCommon)
	}
	// rm: logged; only paths inside the harness folder are really removed, so a test can never
	// delete a real file such as /etc/cron.d/...
	w("rm", `#!/bin/bash
echo "rm $*" >>"$HARNESS_CALLS"
for a in "$@"; do case "$a" in -*) ;; "$HARNESS_DIR"/*) /bin/rm -rf -- "$a";; esac; done
exit 0
`)
	w("ssh-keyscan", "#!/bin/sh\necho 'old.example.com ssh-ed25519 AAAAFAKE'\n")
	w("ssh-keygen", "#!/bin/sh\ncat >/dev/null\necho '256 "+fp+" old (ED25519)'\n")
	// mkdir/rm only act inside the state directory; elsewhere they are logged and skipped.
	for _, n := range []string{"mkdir", "rm"} {
		w(n, fmt.Sprintf(`#!/bin/bash
echo "%s $*" >>"$HARNESS_CALLS"
for a in "$@"; do case "$a" in -*) ;; *) case "$a" in "$HOPOVER_STATE"*|/tmp/*|"$HARNESS_DIR"*) ;; *) exit 0;; esac;; esac; done
exec /usr/bin/%s "$@"
`, n, n))
	}
	w("rsync", fakeCommon+`
if [ -n "${FAIL_RSYNC_ONCE:-}" ] && [ ! -e "$FAIL_RSYNC_ONCE" ]; then : >"$FAIL_RSYNC_ONCE"; echo boom >&2; exit 12; fi
# HARNESS_BLOCK_ON=<text in the command>: the first matching rsync announces itself and hangs until signalled.
if [ -n "${HARNESS_BLOCK_ON:-}" ] && [ ! -e "$HARNESS_DIR/blocked" ]; then case "$*" in *"$HARNESS_BLOCK_ON"*) : >"$HARNESS_DIR/blocked"; exec sleep 60;; esac; fi
exit 0
`)
	w("ssh", fakeCommon+`
# a real ssh reads (and so steals) the caller's stdin, e.g. inside a while-read loop
[ -n "$HARNESS_NODRAIN" ] || cat >/dev/null 2>&1
cmd="${@: -1}"
# fail-ssh: commands containing this text lose their connection.
if [ -s "$HARNESS_DIR/fail-ssh" ]; then case "$cmd" in *"$(cat "$HARNESS_DIR/fail-ssh")"*) exit 255;; esac; fi
case "$cmd" in
  *pg_dumpall*) printf -- '--\n-- PostgreSQL database cluster dump\n--\nCREATE DATABASE app;\n--\n-- PostgreSQL database cluster dump complete\n--\n';;
  *"docker save"*) printf 'IMAGEDATA';;
  *"test -d"*) case "$cmd" in *.db*|*.sqlite3*|*backup-db.sh*|*cleanup-tmp.sh*|*site-snapshot*) echo no;; *) echo yes;; esac;;
  *"test -e"*) case "$cmd" in *-wal*|*-shm*) echo no;; *) echo yes;; esac;;
  *"stat -c"*) cat "$HARNESS_DIR/mode.state" 2>/dev/null || echo 755;;
  *"chmod a-x"*) echo 644 >"$HARNESS_DIR/mode.state";;
  *"chmod 755"*|*'chmod "'*) echo 755 >"$HARNESS_DIR/mode.state";;
  *"systemctl disable"*) echo disabled >"$HARNESS_DIR/timer.state";;
  *"systemctl enable"*) echo enabled >"$HARNESS_DIR/timer.state";;
  *"cat '/"*) echo '0 3 * * * root /usr/local/bin/backup-db.sh >> /var/log/backup-db.log 2>&1';;
  *"is-enabled"*) cat "$HARNESS_DIR/timer.state" 2>/dev/null || echo enabled;;
esac
exit 0
`)
	w("docker", fakeCommon+`
# HARNESS_BLOCK_ON also hangs the first matching docker command, as a slow "compose up" would.
if [ -n "${HARNESS_BLOCK_ON:-}" ] && [ ! -e "$HARNESS_DIR/blocked" ]; then case "$*" in *"$HARNESS_BLOCK_ON"*) : >"$HARNESS_DIR/blocked"; exec sleep 60;; esac; fi
case "$1" in
  image|volume|network) case "$2" in inspect) exit 1;; esac;;
  compose) for a in "$@"; do last="$a"; done; case " $* " in *" ps -q "*) echo "cid-$last";; esac;;
  inspect) case "$*" in *Health*) echo healthy;; *) echo running;; esac;;
  exec) if [ -e "$HARNESS_DIR/fail-psql" ]; then case "$*" in *"psql -q"*"-d postgres") exit 2;; esac; fi; case "$*" in *"count(*)"*) echo 1;; esac; cat >/dev/null 2>&1 </dev/null || true;;
  load) cat >/dev/null;;
esac
exit 0
`)
	return h
}

func (h *harness) script(res *Result) {
	h.sh = filepath.Join(h.dir, "migrate.sh")
	if err := os.WriteFile(h.sh, res.Script, 0o700); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) run(stdin string, args ...string) (string, error) {
	cmd := exec.Command("bash", append([]string{h.sh}, args...)...)
	cmd.Env = []string{"PATH=" + h.bin + ":/usr/bin:/bin", "HOPOVER_STATE=" + h.state, "HOPOVER_LOG=" + filepath.Join(h.dir, "hopover.log"),
		"HARNESS_CALLS=" + h.calls, "HARNESS_DIR=" + h.dir, "FAIL_RSYNC_ONCE=" + os.Getenv("HARNESS_FAIL"), "HARNESS_BLOCK_ON=" + os.Getenv("HARNESS_BLOCK_ON"), "HOME=" + h.dir}
	cmd.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

func (h *harness) callLog() []string {
	b, _ := os.ReadFile(h.calls)
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func index(lines []string, sub string, from int) int {
	for i := max(from, 0); i < len(lines); i++ {
		if strings.Contains(lines[i], sub) {
			return i
		}
	}
	return -1
}

func TestHarnessFullFlowAndResume(t *testing.T) {
	h := newHarness(t)
	h.script(mk(t, load(t), goldenSel))

	if out, err := h.run("", "prepare"); err != nil {
		t.Fatalf("prepare: %v\n%s", err, out)
	}
	for _, s := range []string{"preflight", "packages", "networks", "images"} {
		if _, err := os.Stat(filepath.Join(h.state, "done", s)); err != nil {
			t.Errorf("step %s not recorded", s)
		}
	}

	// First copy fails once: the failure is explained and a re-run resumes.
	t.Setenv("HARNESS_FAIL", filepath.Join(h.dir, "failed-once"))
	out, err := h.run("", "copy")
	if err == nil {
		t.Fatalf("copy should have failed once:\n%s", out)
	}
	if !strings.Contains(out, "FAILED at step 'copy-first'") || !strings.Contains(out, "run the same command again") {
		t.Errorf("failure not explained:\n%s", out)
	}
	if _, e := os.Stat(filepath.Join(h.state, "done", "copy-first")); e == nil {
		t.Error("failed step recorded as done")
	}
	out, err = h.run("", "copy")
	if err != nil {
		t.Fatalf("resume: %v\n%s", err, out)
	}
	for _, s := range []string{"copy-first", "volumes", "jobs-pending"} {
		if _, e := os.Stat(filepath.Join(h.state, "done", s)); e != nil {
			t.Errorf("step %s not done after resume", s)
		}
	}
	// A third run skips everything.
	out, _ = h.run("", "copy")
	if strings.Count(out, "skip   ") != 3 || strings.Contains(out, "start  ") {
		t.Errorf("finished steps must be skipped:\n%s", out)
	}

	// Cutover needs confirmation.
	if out, err := h.run("no\n", "cutover"); err == nil || !strings.Contains(out, "aborted by user") {
		t.Errorf("cutover without confirmation must abort:\n%s", out)
	}
	if _, e := os.Stat(filepath.Join(h.state, "done", "cut-stop-apps")); e == nil {
		t.Fatal("cutover ran without confirmation")
	}
	if out, err := h.run("", "cutover", "--yes"); err != nil {
		t.Fatalf("cutover: %v\n%s", err, out)
	}
	if _, e := os.Stat(filepath.Join(h.state, "dumps", "pg1.sql")); e != nil {
		t.Error("dump not saved")
	}
	fi, _ := os.Stat(filepath.Join(h.state, "dumps"))
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("dump dir mode %v", fi.Mode().Perm())
	}

	// Order at cutover: stop apps, dump, stop db, final sync, restore, start.
	calls := h.callLog()
	iStop := index(calls, "docker stop -t 30 'app1-web-1'", 0)
	iDump := index(calls, "pg_dumpall", iStop)
	iDB := index(calls, "docker stop -t 60", iDump)
	iFinal := index(calls, "--delete", iDB)
	iUp := index(calls, "compose -p app1", iFinal)
	for n, i := range map[string]int{"stop": iStop, "dump": iDump, "stop db": iDB, "final sync": iFinal, "start": iUp} {
		if i < 0 {
			t.Fatalf("%s not found in call log", n)
		}
	}
	if index(calls, "docker stop -t 30 'npm'", 0) < 0 {
		t.Error("the Nginx Proxy Manager container must be stopped before its data is copied")
	}
	if w, wk := index(calls, "app1-worker-1", 0), index(calls, "app1-web-1", 0); wk > w {
		t.Error("containers must be stopped in reverse dependency order (web before worker)")
	}

	// Safety: before cutover nothing runs --delete; no remote command removes anything.
	if first := index(calls, "--delete", 0); first < iDB {
		t.Errorf("--delete used before the final sync (call %d)", first)
	}
	rm := regexp.MustCompile(`(^|[\s;&|'])(rm|rmdir|mv|shred|truncate)\s|docker (rm|volume rm|compose down|system prune)|--remove-source`)
	for _, c := range calls {
		if !strings.HasPrefix(c, "ssh ") {
			continue
		}
		c = strings.ReplaceAll(c, `rm -f "$t"`, "")
		if rm.MatchString(c) {
			t.Errorf("remote command removes data: %s", c)
		}
	}
	// Every rsync pulls from the old server into a local path.
	for _, c := range calls {
		if strings.HasPrefix(c, "rsync ") && !strings.Contains(c, "root@old.example.com:") {
			t.Errorf("rsync without the old server as source: %s", c)
		}
	}
	// No job was installed here.
	for _, c := range calls {
		if strings.HasPrefix(c, "install ") {
			t.Errorf("a job was installed before enable-jobs: %s", c)
		}
	}

	// Rollback restarts what was stopped and restores the jobs.
	if out, err := h.run("", "rollback-old", "--yes"); err != nil {
		t.Fatalf("rollback: %v\n%s", err, out)
	}
	calls = h.callLog()
	if index(calls, "docker start 'app1-db-1'", 0) < 0 || index(calls, "chmod 755", 0) < 0 {
		t.Error("rollback did not restore containers and jobs")
	}
	// Every container the cutover stopped must be started again (ssh inside a read loop
	// once swallowed the list, so only the first one came back).
	for _, c := range []string{"app1-web-1", "app1-db-1"} {
		if index(calls, "docker start '"+c+"'", 0) < 0 {
			t.Errorf("rollback did not restart %s", c)
		}
	}
	if _, e := os.Stat(filepath.Join(h.state, "done", "cut-stop-apps")); e == nil {
		t.Error("rollback must let cutover run again")
	}

	// After a rollback the jobs run on the old server again: enabling them here would run them twice.
	if out, err := h.run("", "enable-jobs", "--yes"); err == nil || !strings.Contains(out, "run twice") {
		t.Errorf("enable-jobs after a rollback must be refused: %v\n%s", err, out)
	}
	if out, err := h.run("", "cutover", "--yes"); err != nil {
		t.Fatalf("second cutover: %v\n%s", err, out)
	}
	// enable-jobs installs the saved definitions.
	if out, err := h.run("", "enable-jobs", "--yes"); err != nil {
		t.Fatalf("enable-jobs: %v\n%s", err, out)
	} else if !strings.Contains(out, "MERGE BY HAND") {
		t.Errorf("shared crontabs must be left for a manual merge:\n%s", out)
	}
	if index(h.callLog(), "install -m 0644", 0) < 0 {
		t.Error("enable-jobs installed nothing")
	}
	hasLine := func(calls []string, line string) bool {
		for _, c := range calls {
			if c == line || strings.HasPrefix(c, line+" ") {
				return true
			}
		}
		return false
	}
	if hasLine(h.callLog(), "systemctl disable --now weekly-sync.timer") {
		t.Error("nothing may be uninstalled on this server before a rollback")
	}

	// Rolling back after enable-jobs must take the jobs out of this server again,
	// or both servers would run them.
	if out, err := h.run("", "rollback-old", "--yes"); err != nil {
		t.Fatalf("rollback after enable-jobs: %v\n%s", err, out)
	}
	calls = h.callLog()
	if !hasLine(calls, "systemctl disable --now weekly-sync.timer") {
		t.Error("rollback left the timer enabled on this server")
	}
	if !hasLine(calls, "rm -f -- /etc/cron.d/backup-db") {
		t.Error("rollback left the cron file installed on this server")
	}
	if _, e := os.Stat(filepath.Join(h.state, "jobs-enabled")); e == nil {
		t.Error("the jobs-enabled marker must be cleared by rollback")
	}
}

func TestHarnessWrongHostKeyStops(t *testing.T) {
	h := newHarness(t)
	h.script(mk(t, load(t), goldenSel))
	// The fake ssh-keygen reports another fingerprint.
	os.WriteFile(filepath.Join(h.bin, "ssh-keygen"), []byte("#!/bin/sh\ncat >/dev/null\necho '256 SHA256:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB x (ED25519)'\n"), 0o755)
	out, err := h.run("", "prepare")
	if err == nil || !strings.Contains(out, "host key does not match") {
		t.Fatalf("a wrong host key must stop the run:\n%s", out)
	}
	for _, c := range h.callLog() {
		if strings.HasPrefix(c, "ssh ") || strings.HasPrefix(c, "rsync ") {
			t.Errorf("connected despite a wrong host key: %s", c)
		}
	}
}

func TestHarnessRefusesNonRoot(t *testing.T) {
	h := newHarness(t)
	h.script(mk(t, load(t), goldenSel))
	os.WriteFile(filepath.Join(h.bin, "id"), []byte("#!/bin/sh\necho 1000\n"), 0o755)
	if out, err := h.run("", "prepare"); err == nil || !strings.Contains(out, "as root") {
		t.Fatalf("non-root must be refused:\n%s", out)
	}
}

func TestHarnessEventsManifestAndSingleRun(t *testing.T) {
	h := newHarness(t)
	h.script(mk(t, load(t), goldenSel))
	if out, err := h.run("", "prepare"); err != nil {
		t.Fatalf("prepare: %v\n%s", err, out)
	}
	steps, _ := os.ReadFile(filepath.Join(h.state, "steps.tsv"))
	for _, want := range []string{"preflight\tprepare\t", "copy-first\tcopy\t", "cut-dump-pg1\tcutover\t", "start-p1\tstart\t", "verify\tverify\t"} {
		if !strings.Contains(string(steps), want) {
			t.Errorf("steps.tsv lacks %q:\n%s", want, steps)
		}
	}
	ev, _ := os.ReadFile(filepath.Join(h.state, "events.log"))
	if !strings.Contains(string(ev), "\tstart\tpreflight\t") || !strings.Contains(string(ev), "\tdone\tpreflight\t") {
		t.Errorf("events.log:\n%s", ev)
	}
	if _, err := os.Stat(filepath.Join(h.state, "run.pid")); err == nil {
		t.Error("run.pid left behind")
	}
	if b, _ := os.ReadFile(filepath.Join(h.state, "pairing.json")); !strings.Contains(string(b), `"old_sudo":0`) {
		t.Errorf("pairing.json: %s", b)
	}
	if fi, err := os.Stat(filepath.Join(h.state, "ssh-old")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("ssh-old wrapper: %v", err)
	}
	// A live pid in run.pid stops a second run.
	sl := exec.Command("sleep", "30")
	sl.Start()
	defer sl.Process.Kill()
	os.WriteFile(filepath.Join(h.state, "run.pid"), []byte(fmt.Sprint(sl.Process.Pid)), 0o600)
	if out, err := h.run("", "prepare"); err == nil || !strings.Contains(out, "another run") {
		t.Errorf("a second concurrent run must be refused:\n%s", out)
	}
	// A stale pid does not.
	os.WriteFile(filepath.Join(h.state, "run.pid"), []byte("999999"), 0o600)
	if out, err := h.run("", "prepare"); err != nil {
		t.Errorf("stale pid blocked a run: %v\n%s", err, out)
	}
	// Failures are recorded as events.
	t.Setenv("HARNESS_FAIL", filepath.Join(h.dir, "f2"))
	h.run("", "copy")
	ev, _ = os.ReadFile(filepath.Join(h.state, "events.log"))
	if !strings.Contains(string(ev), "\tfail\tcopy-first\texit 12") {
		t.Errorf("failure event missing:\n%s", ev)
	}
}
