package migrate

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// interrupted starts the script, waits until the first rsync that contains
// blockOn hangs, then sends sig to the whole process group (like Ctrl-C or a
// kill of the terminal session) and returns the output and exit error.
func (h *harness) interrupted(sig syscall.Signal, blockOn string, args ...string) (string, error) {
	h.t.Helper()
	os.Remove(filepath.Join(h.dir, "blocked"))
	cmd := exec.Command("bash", append([]string{h.sh}, args...)...)
	cmd.Env = []string{"PATH=" + h.bin + ":/usr/bin:/bin", "HOPOVER_STATE=" + h.state, "HOPOVER_LOG=" + filepath.Join(h.dir, "hopover.log"),
		"HARNESS_CALLS=" + h.calls, "HARNESS_DIR=" + h.dir, "HARNESS_BLOCK_ON=" + blockOn, "HOME=" + h.dir}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for i := 0; i < 500; i++ {
		if _, err := os.Stat(filepath.Join(h.dir, "blocked")); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(h.dir, "blocked")); err != nil {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		h.t.Fatalf("the script never reached %q:\n%s", blockOn, out.String())
	}
	syscall.Kill(-cmd.Process.Pid, sig)
	select {
	case err := <-done:
		return out.String(), err
	case <-time.After(10 * time.Second):
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		h.t.Fatalf("the script did not stop after %v:\n%s", sig, out.String())
	}
	return "", nil
}

func (h *harness) done(step string) bool {
	_, err := os.Stat(filepath.Join(h.state, "done", step))
	return err == nil
}

func (h *harness) verified() int {
	b, _ := os.ReadFile(filepath.Join(h.state, "events.log"))
	return strings.Count(string(b), "\tdone\tverify\t")
}

func (h *harness) file(name string) string {
	b, _ := os.ReadFile(filepath.Join(h.dir, name))
	return strings.TrimSpace(string(b))
}

func prepared(t *testing.T) *harness {
	h := newHarness(t)
	h.script(mk(t, load(t), goldenSel))
	for _, ph := range []string{"prepare", "copy"} {
		if out, err := h.run("", ph); err != nil {
			t.Fatalf("%s: %v\n%s", ph, err, out)
		}
	}
	return h
}

// Ctrl-C in the middle of the first copy: the step is not recorded as done,
// the failure is explained and shown to `hopover watch`, and the same command
// finishes the job.
func TestInterruptDuringCopyThenResume(t *testing.T) {
	h := newHarness(t)
	h.script(mk(t, load(t), goldenSel))
	if out, err := h.run("", "prepare"); err != nil {
		t.Fatalf("prepare: %v\n%s", err, out)
	}
	out, err := h.interrupted(syscall.SIGINT, "root@old.example.com:", "copy")
	if err == nil {
		t.Fatalf("an interrupted run must not exit 0:\n%s", out)
	}
	if !strings.Contains(out, "INTERRUPTED at step 'copy-first'") || !strings.Contains(out, "same command again") {
		t.Errorf("interruption not explained:\n%s", out)
	}
	if h.done("copy-first") {
		t.Error("an interrupted step is recorded as done")
	}
	if _, e := os.Stat(filepath.Join(h.state, "run.pid")); e == nil {
		t.Error("run.pid left behind after an interrupt")
	}
	ev, _ := os.ReadFile(filepath.Join(h.state, "events.log"))
	if !strings.Contains(string(ev), "\tfail\tcopy-first\tinterrupted (INT)") {
		t.Errorf("watch page would show the step running forever; events.log:\n%s", ev)
	}
	os.Remove(filepath.Join(h.dir, "blocked"))
	if out, err := h.run("", "copy"); err != nil {
		t.Fatalf("resume: %v\n%s", err, out)
	}
	for _, s := range []string{"copy-first", "volumes", "jobs-pending"} {
		if !h.done(s) {
			t.Errorf("%s not done after resume", s)
		}
	}
}

// A hard kill (no chance to clean up) in the middle of cutover, after the apps
// and the database were stopped. The resumed cutover must finish, and a later
// rollback must still be able to put every job back exactly as it was.
func TestKillDuringCutoverResumeThenRollbackRestoresJobs(t *testing.T) {
	h := prepared(t)
	out, err := h.interrupted(syscall.SIGKILL, "--delete", "cutover", "--yes")
	if err == nil {
		t.Fatalf("killed run reported success:\n%s", out)
	}
	for _, s := range []string{"cut-disable-jobs", "cut-stop-apps", "cut-dump-pg1", "cut-stop-db"} {
		if !h.done(s) {
			t.Errorf("%s should have finished before the kill", s)
		}
	}
	if h.done("cut-final-sync") {
		t.Fatal("the interrupted step is recorded as done")
	}
	if h.file("timer.state") != "disabled" || h.file("mode.state") != "644" {
		t.Fatalf("setup: jobs were not disabled before the kill (timer=%q mode=%q)", h.file("timer.state"), h.file("mode.state"))
	}
	if _, e := os.Stat(filepath.Join(h.state, "run.pid")); e != nil {
		t.Fatal("expected a stale run.pid after SIGKILL")
	}
	// An interrupt inside the job step itself repeats that step on resume; reset-step
	// forces the same thing: the jobs are already disabled when the step runs again.
	if out, err := h.run("", "reset-step", "cut-disable-jobs"); err != nil {
		t.Fatalf("reset-step: %v\n%s", err, out)
	}
	os.Remove(filepath.Join(h.dir, "blocked"))
	if out, err := h.run("", "cutover", "--yes"); err != nil {
		t.Fatalf("resume after kill: %v\n%s", err, out)
	}
	if !h.done("cut-final-sync") || h.verified() != 1 {
		t.Error("resumed cutover did not finish")
	}
	if out, err := h.run("", "rollback-old", "--yes"); err != nil {
		t.Fatalf("rollback: %v\n%s", err, out)
	}
	if h.file("timer.state") != "enabled" {
		t.Errorf("rollback left the timer %q: the saved state was overwritten when the step was repeated", h.file("timer.state"))
	}
	if h.file("mode.state") != "755" {
		t.Errorf("rollback left the script mode %q: the saved mode was overwritten when the step was repeated", h.file("mode.state"))
	}
}

func TestJobBackupsAreWrittenAtomicallyAndKeptOnRepeat(t *testing.T) {
	s := string(mk(t, load(t), goldenSel).Script)
	if !strings.Contains(s, `.part" && mv `) && !strings.Contains(s, `.part'`) {
		t.Error("job backups must be written to a .part file and renamed, so an interrupt cannot leave half a copy that rollback would write back")
	}
	if strings.Contains(s, `>"$STATE/jobs-bak"'/`) && !strings.Contains(s, ".part") {
		t.Error("backup written in place")
	}
}

// Rollback, then cutover again (the rehearsal does this): the new server's
// copies are stopped by the rollback, the second cutover starts from a clean
// PostgreSQL and restores the NEW dump, and nothing that is only on the new
// server is touched by anything but that restore.
func TestRollbackThenCutoverAgainRestoresAgain(t *testing.T) {
	h := prepared(t)
	if out, err := h.run("", "cutover", "--yes"); err != nil {
		t.Fatalf("cutover: %v\n%s", err, out)
	}
	if !h.done("start-restore-pg1") || !h.done("start-p1") {
		t.Fatal("setup: start steps not done")
	}
	if out, err := h.run("", "rollback-old", "--yes"); err != nil {
		t.Fatalf("rollback: %v\n%s", err, out)
	}
	for _, s := range []string{"cut-disable-jobs", "cut-final-sync", "start-restore-pg1", "start-p1"} {
		if h.done(s) {
			t.Errorf("rollback left step %s recorded: a second cutover would skip it and keep stale data on the new server", s)
		}
	}
	calls := h.callLog()
	iRB := index(calls, "docker start 'app1-db-1'", 0)
	iStop := -1
	for i, c := range calls {
		if strings.HasPrefix(c, "docker compose -p app1 ") && strings.HasSuffix(c, " stop") {
			iStop = i
		}
	}
	if iStop < 0 {
		t.Fatal("rollback must stop the copies that cutover started on the new server")
	}
	if iRB >= 0 && iStop > iRB {
		t.Error("the new copies must be stopped BEFORE the old containers are started again (never two live copies)")
	}
	n := len(calls)
	if out, err := h.run("", "cutover", "--yes"); err != nil {
		t.Fatalf("second cutover: %v\n%s", err, out)
	}
	after := h.callLog()[n:]
	if index(after, "pg_dumpall", 0) < 0 {
		t.Error("second cutover did not dump again")
	}
	restores := 0
	for _, c := range after {
		if strings.HasPrefix(c, "docker exec -i") && strings.Contains(c, "psql -q") {
			restores++
		}
	}
	if restores < 2 { // one cleanup of the target cluster, one restore
		t.Errorf("second cutover restored %d time(s): expected a clean-up and a restore", restores)
	}
	if h.verified() != 2 {
		t.Error("second cutover did not finish")
	}
	sc := string(mk(t, load(t), goldenSel).Script)
	if !strings.Contains(sc, "drop database if exists %I") {
		t.Error("the restore must start from a clean cluster, or tables without a primary key end up with doubled rows")
	}
}

// Steps send the output of docker to a log file. Bash runs the signal handler while that redirect
// is still in force, so the "INTERRUPTED" explanation used to land in logs/docker.log and the
// terminal showed nothing (found in the first real-VM run).
func TestInterruptDuringARedirectedDockerCommandStillExplainsOnTheTerminal(t *testing.T) {
	h := prepared(t)
	out, err := h.interrupted(syscall.SIGINT, "up -d --no-deps", "cutover", "--yes")
	if err == nil {
		t.Fatalf("an interrupted run must not exit 0:\n%s", out)
	}
	if !strings.Contains(out, "INTERRUPTED at step") || !strings.Contains(out, "same command again") {
		t.Errorf("the explanation did not reach the terminal:\n%s", out)
	}
}
