package migrate

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A live run: stdin is an open pipe, so the script waits at its question like it does at a
// terminal, and the test plays the part of the person (typing) or of the page (a file).
type liveRun struct {
	h     *harness
	cmd   *exec.Cmd
	in    io.WriteCloser
	out   *bytes.Buffer
	done  chan error
	reqAt string
}

func (h *harness) live(args ...string) *liveRun {
	h.t.Helper()
	cmd := exec.Command("bash", append([]string{h.sh}, args...)...)
	cmd.Env = []string{"PATH=" + h.bin + ":/usr/bin:/bin", "HOPOVER_STATE=" + h.state, "HOPOVER_LOG=" + filepath.Join(h.dir, "hopover.log"),
		"HARNESS_CALLS=" + h.calls, "HARNESS_DIR=" + h.dir, "HARNESS_NODRAIN=1", "HOME=" + h.dir}
	in, _ := cmd.StdinPipe()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	l := &liveRun{h: h, cmd: cmd, in: in, out: &out, done: make(chan error, 1), reqAt: filepath.Join(h.state, "approval-request.json")}
	go func() { l.done <- cmd.Wait() }()
	return l
}

type request struct {
	RunID string `json:"run_id"`
	ID    string `json:"id"`
	Nonce string `json:"nonce"`
}

// request waits for the script to ask a page-answerable question.
func (l *liveRun) request(id string) request {
	l.h.t.Helper()
	for i := 0; i < 600; i++ {
		if b, err := os.ReadFile(l.reqAt); err == nil {
			var r request
			if json.Unmarshal(b, &r) == nil && r.ID == id && r.Nonce != "" {
				return r
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	l.h.t.Fatalf("the script never asked %q:\n%s", id, l.out.String())
	return request{}
}

func (l *liveRun) approve(file, content string) {
	l.h.t.Helper()
	dir := filepath.Join(l.h.state, "approvals")
	if err := os.WriteFile(filepath.Join(dir, file+".part"), []byte(content+"\n"), 0o600); err != nil {
		l.h.t.Fatal(err)
	}
	os.Rename(filepath.Join(dir, file+".part"), filepath.Join(dir, file))
}

func (l *liveRun) finish() (string, error) {
	l.h.t.Helper()
	l.in.Close()
	select {
	case err := <-l.done:
		return l.out.String(), err
	case <-time.After(60 * time.Second):
		l.cmd.Process.Kill()
		l.h.t.Fatalf("the script did not finish:\n%s", l.out.String())
	}
	return "", nil
}

// wait lets the run finish with its input still open (the person has not left).
func (l *liveRun) wait() (string, error) {
	l.h.t.Helper()
	select {
	case err := <-l.done:
		l.in.Close()
		return l.out.String(), err
	case <-time.After(60 * time.Second):
		l.cmd.Process.Kill()
		l.h.t.Fatalf("the script did not finish:\n%s", l.out.String())
	}
	return "", nil
}

func (h *harness) readyForCutover() {
	h.t.Helper()
	for _, a := range []string{"prepare", "copy"} {
		if out, err := h.run("", a); err != nil {
			h.t.Fatalf("%s: %v\n%s", a, err, out)
		}
	}
}

func (h *harness) events() string {
	b, _ := os.ReadFile(filepath.Join(h.state, "events.log"))
	return string(b)
}

func TestApprovalFromThePageWorksOnceForThisRunOnly(t *testing.T) {
	h := newHarness(t)
	h.script(mk(t, load(t), goldenSel))
	h.readyForCutover()

	// A file left over from an earlier run (or planted) must not approve anything.
	os.MkdirAll(filepath.Join(h.state, "approvals"), 0o700)
	os.WriteFile(filepath.Join(h.state, "approvals", "0123456789abcdef0123456789abcdef.cutover"), []byte("approved 0123456789abcdef0123456789abcdef cutover x\n"), 0o600)

	l := h.live("cutover")
	req := l.request("cutover")
	if len(req.RunID) != 32 {
		t.Fatalf("run id: %q", req.RunID)
	}
	if b, _ := os.ReadFile(filepath.Join(h.state, "run.id")); strings.TrimSpace(string(b)) != req.RunID {
		t.Error("the request must carry this run's id")
	}
	if _, err := os.Stat(filepath.Join(h.state, "approvals", "0123456789abcdef0123456789abcdef.cutover")); err == nil {
		t.Error("an approval file from an earlier run must be purged when a run starts")
	}
	// Wrong run, wrong question, wrong code: nothing happens.
	l.approve("ffffffffffffffffffffffffffffffff.cutover", "approved ffffffffffffffffffffffffffffffff cutover "+req.Nonce)
	l.approve(req.RunID+".start", "approved "+req.RunID+" start "+req.Nonce)
	l.approve(req.RunID+".cutover", "approved "+req.RunID+" cutover not-the-code")
	time.Sleep(2500 * time.Millisecond)
	if h.done("cut-disable-jobs") {
		t.Fatal("a wrong approval started the cutover")
	}
	// The right one.
	l.approve(req.RunID+".cutover", "approved "+req.RunID+" cutover "+req.Nonce)
	req2 := l.request("start")
	if req2.Nonce == req.Nonce {
		t.Error("every question needs its own code")
	}
	if _, err := os.Stat(filepath.Join(h.state, "approvals", req.RunID+".cutover")); err == nil {
		t.Error("an approval must be removed when it is used (single use)")
	}
	// The first approval must not answer the second question either.
	l.approve(req.RunID+".start", "approved "+req.RunID+" cutover "+req.Nonce)
	time.Sleep(2200 * time.Millisecond)
	if h.done("start-p1") {
		t.Fatal("the first approval answered the second question")
	}
	l.approve(req.RunID+".start", "approved "+req.RunID+" start "+req2.Nonce)
	out, err := l.wait()
	if err != nil {
		t.Fatalf("cutover: %v\n%s", err, out)
	}
	ev := h.events()
	if !strings.Contains(ev, "\tapproved\tcutover\tpage") || !strings.Contains(ev, "\tapproved\tstart\tpage") {
		t.Errorf("approvals from the page must be recorded:\n%s", ev)
	}
	for _, f := range []string{"run.id", "approval-request.json"} {
		if _, err := os.Stat(filepath.Join(h.state, f)); err == nil {
			t.Errorf("%s must be gone when the run ends", f)
		}
	}

	// A second run needs its own approval: the old id means nothing now.
	h.run("yes\nyes\n", "rollback-old")
	l2 := h.live("cutover")
	r2 := l2.request("cutover")
	if r2.RunID == req.RunID {
		t.Error("a new run must have a new id")
	}
	l2.approve(req.RunID+".cutover", "approved "+req.RunID+" cutover "+req.Nonce)
	time.Sleep(2200 * time.Millisecond)
	if h.done("cut-disable-jobs") {
		t.Fatal("an approval from an earlier run was accepted")
	}
	if out, err := l2.finish(); err == nil {
		t.Errorf("without an answer the run must stop, not continue:\n%s", out)
	}
}

func TestTerminalAnswerStillWorksAndIsRecorded(t *testing.T) {
	h := newHarness(t)
	h.script(mk(t, load(t), goldenSel))
	h.readyForCutover()
	l := h.live("cutover")
	l.request("cutover")
	l.in.Write([]byte("yes\n"))
	l.request("start")
	l.in.Write([]byte("yes\n"))
	out, err := l.wait()
	if err != nil {
		t.Fatalf("cutover: %v\n%s", err, out)
	}
	if !strings.Contains(h.events(), "\tapproved\tcutover\tterminal") {
		t.Error("a terminal approval must be recorded")
	}
	// Anything but yes stops it.
	h.run("yes\nyes\n", "rollback-old")
	l = h.live("cutover")
	l.request("cutover")
	l.in.Write([]byte("no\n"))
	if _, err := l.finish(); err == nil || h.done("cut-disable-jobs") {
		t.Error("'no' must stop the cutover before anything changes")
	}
}

func TestDowntimeIsMeasuredOnOneClockAndOnlyWhenVerified(t *testing.T) {
	h := newHarness(t)
	h.script(mk(t, load(t), goldenSel))
	h.readyForCutover()
	if out, err := h.run("", "cutover", "--yes"); err != nil {
		t.Fatalf("cutover: %v\n%s", err, out)
	}
	rd := func(f string) int64 {
		b, err := os.ReadFile(filepath.Join(h.state, f))
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		return n
	}
	s, e := rd("downtime-start"), rd("downtime-end")
	if e < s || e-s > 120000 {
		t.Errorf("implausible downtime: start %d end %d", s, e)
	}
	ev := h.events()
	iStop := strings.Index(ev, "\tstart\tcut-stop-apps\t")
	iStart := strings.Index(ev, "\tmark\tdowntime-start\t")
	iVer := strings.Index(ev, "\tdone\tverify")
	iEnd := strings.Index(ev, "\tmark\tdowntime-end\t")
	if !(iStop >= 0 && iStop < iStart && iStart < iEnd && iEnd < iVer+200 && iVer >= 0) {
		t.Errorf("marks out of order (stop %d, start %d, verify %d, end %d):\n%s", iStop, iStart, iVer, iEnd, ev)
	}
	// Rollback forgets the figure.
	h.run("yes\n", "rollback-old")
	ev2 := h.events()
	for _, id := range []string{"cut-stop-apps", "cut-final-sync", "start-p1", "verify"} {
		if !strings.Contains(ev2, "\treset\t"+id+"\t") {
			t.Errorf("rollback must record that %s is undone (the page reads the event log)", id)
		}
	}
	if strings.Contains(ev2, "\treset\tcopy-first\t") || strings.Contains(ev2, "\treset\tpreflight\t") {
		t.Error("the first copy and prepare steps stay done")
	}
	for _, f := range []string{"downtime-start", "downtime-end"} {
		if _, err := os.Stat(filepath.Join(h.state, f)); err == nil {
			t.Errorf("rollback must clear %s", f)
		}
	}
}

// A step that ends through die (for example failed verification) must be shown as
// failed, not as "interrupted"; the page decides from the event log.
func TestDieRecordsAFailEventForTheCurrentStep(t *testing.T) {
	s := string(mk(t, load(t), goldenSel).Script)
	i := strings.Index(s, "\ndie() ")
	if i < 0 {
		t.Fatal("die() not found")
	}
	line := s[i+1 : i+1+strings.Index(s[i+1:], "\n")]
	if !strings.Contains(line, `event fail "$CURRENT_STEP"`) {
		t.Errorf("die does not record a fail event: %s", line)
	}
}
