// Package watch serves the page on the NEW server: live progress of a generated migration
// script, the config review, the cutover approval and the finish view. It sits behind the
// same one-time link, session and CSRF protection as the selection page.
//
// What it can do is deliberately small: read the script's state directory, run exactly one
// fixed read-only command on the old server through the script's pinned SSH wrapper, answer
// one of the script's two questions (cutover, start) for that exact run, and, when set up,
// plan/apply/undo config changes through internal/review. It cannot start, stop, pause or
// roll back a migration.
package watch

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/aljaz-h/hopover/internal/pair"
	"github.com/aljaz-h/hopover/internal/redact"
)

type Step struct {
	ID       string `json:"id"`
	Phase    string `json:"phase"`
	Desc     string `json:"desc"`
	Status   string `json:"status"` // pending | running | done | skipped | failed | interrupted
	Started  string `json:"started,omitempty"`
	Finished string `json:"finished,omitempty"`
	Note     string `json:"note,omitempty"`
	Detail   string `json:"detail,omitempty"` // failure reason
}

type Transfer struct {
	Bytes   string `json:"bytes"`
	Percent int    `json:"percent"`
	Rate    string `json:"rate"`
	ETA     string `json:"eta"`
}

type Container struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

type OldServer struct {
	Checked    string      `json:"checked_at,omitempty"`
	Reachable  bool        `json:"reachable"`
	Error      string      `json:"error,omitempty"`
	Containers []Container `json:"containers"`
	Source     string      `json:"source,omitempty"` // paired | ssh
}

type Progress struct {
	Now      string    `json:"now"`
	Running  bool      `json:"running"`
	Steps    []Step    `json:"steps"`
	Done     int       `json:"done"`
	Total    int       `json:"total"`
	Transfer *Transfer `json:"transfer,omitempty"`
	Log      []string  `json:"log"`
	Old      OldServer `json:"old"`

	Host     string    `json:"host"`
	Script   string    `json:"script,omitempty"`
	Approval *Approval `json:"approval,omitempty"`
	Verified bool      `json:"verified"`
	Downtime *Downtime `json:"downtime,omitempty"`

	Plan        *Plan    `json:"plan,omitempty"` // nil: the script was made by an older Hopover
	Manual      []string `json:"manual"`         // work the script leaves to the person
	Checks      []Check  `json:"checks"`         // what the last verification looked at
	JobsEnabled bool     `json:"jobs_enabled"`

	Pair *pair.Snapshot `json:"pair,omitempty"` // nil: pairing is not turned on for this page
}

// Plan is what the script says it will do, so the person can see it before approving.
type Plan struct {
	Stop    []string `json:"stop"`  // containers on the old server
	Dump    []string `json:"dump"`  // PostgreSQL containers dumped and restored
	Start   []string `json:"start"` // project/service started here
	Warning string   `json:"warning,omitempty"`
}

// Check is one line of the verification.
type Check struct {
	Result string `json:"result"` // ok | bad | skip | note
	Text   string `json:"text"`
}

// Approval is a question the running script is waiting for the person to answer.
type Approval struct {
	RunID string `json:"run_id"`
	ID    string `json:"id"` // cutover | start
	Word  string `json:"word"`
	At    string `json:"at"`
}

// Downtime is measured by the script on this server's clock, from just before the first old
// app was stopped to the moment verification passed. It exists only for a verified run.
type Downtime struct {
	Ms int64 `json:"ms"`
}

// tail reads at most max bytes from the end of a regular file without
// following symlinks.
func tail(path string, max int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	off := fi.Size() - max
	if off < 0 {
		off = 0
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(f, max))
}

var reProgress = regexp.MustCompile(`([0-9][0-9,]*)\s+([0-9]{1,3})%\s+([0-9.]+[kKMGT]?B/s)\s+([0-9]+:[0-9]{2}:[0-9]{2})`)

func clean(s string, n int) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 0x20 && r != 0x7f {
			b.WriteRune(r)
		}
	}
	out := redact.Text(b.String())
	if len(out) > n {
		out = strings.ToValidUTF8(out[:n], "")
	}
	return out
}

// Progress builds the current picture from the state directory.
func (s *Server) Progress() Progress {
	p := Progress{Now: time.Now().UTC().Format(time.RFC3339), Steps: []Step{}, Log: []string{}, Manual: []string{}, Checks: []Check{}}
	p.Running = s.running()

	idx := map[string]int{}
	if b, err := tail(filepath.Join(s.state, "steps.tsv"), 256<<10); err == nil {
		sc := bufio.NewScanner(strings.NewReader(string(b)))
		for sc.Scan() {
			f := strings.SplitN(sc.Text(), "\t", 3)
			if len(f) == 3 && f[0] != "" {
				idx[f[0]] = len(p.Steps)
				p.Steps = append(p.Steps, Step{ID: clean(f[0], 60), Phase: clean(f[1], 20), Desc: clean(f[2], 200), Status: "pending"})
			}
		}
	}
	if b, err := tail(filepath.Join(s.state, "events.log"), 1<<20); err == nil {
		sc := bufio.NewScanner(strings.NewReader(string(b)))
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			f := strings.SplitN(sc.Text(), "\t", 4)
			if len(f) < 3 {
				continue
			}
			i, ok := idx[f[2]]
			if !ok {
				continue
			}
			st := &p.Steps[i]
			detail := ""
			if len(f) == 4 {
				detail = clean(f[3], 300)
			}
			switch f[1] {
			case "start":
				st.Status, st.Started, st.Finished, st.Note, st.Detail = "running", f[0], "", "", ""
			case "done":
				st.Status, st.Finished = "done", f[0]
			case "skip":
				if st.Status == "pending" {
					st.Status = "skipped"
				}
			case "fail":
				st.Status, st.Finished, st.Detail = "failed", f[0], detail
			case "reset":
				*st = Step{ID: st.ID, Phase: st.Phase, Desc: st.Desc, Status: "pending"}
			case "note":
				st.Note = detail
			}
		}
	}
	for i := range p.Steps {
		st := &p.Steps[i]
		if _, err := os.Lstat(filepath.Join(s.state, "done", st.ID)); err == nil && st.Status != "running" && st.Status != "failed" {
			if st.Status == "pending" {
				st.Status = "skipped"
			}
		}
		if st.Status == "running" && !p.Running {
			st.Status = "interrupted"
		}
		if st.Status == "done" || st.Status == "skipped" {
			p.Done++
		}
	}
	p.Total = len(p.Steps)

	// Only while a step is actually running: while the script waits for an approval the last
	// rsync line in the log is old news and "Copying now 0%" would be wrong.
	stepRunning := false
	for _, st := range p.Steps {
		if st.Status == "running" {
			stepRunning = true
		}
	}
	if b, err := tail(filepath.Join(s.state, "logs", "rsync.log"), 8<<10); err == nil && p.Running && stepRunning {
		txt := strings.ReplaceAll(string(b), "\r", "\n")
		if all := reProgress.FindAllStringSubmatch(txt, -1); len(all) > 0 {
			m := all[len(all)-1]
			pc, _ := strconv.Atoi(m[2])
			p.Transfer = &Transfer{Bytes: m[1], Percent: pc, Rate: m[3], ETA: m[4]}
		}
	}

	if lp := s.logPath(); lp != "" {
		if b, err := tail(lp, 64<<10); err == nil {
			lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
			if len(lines) > 120 {
				lines = lines[len(lines)-120:]
			}
			for _, l := range lines {
				p.Log = append(p.Log, clean(l, 300))
			}
		}
	}
	if s.pair != nil {
		snap := s.pair.Snapshot()
		p.Pair = &snap
	}
	if p.Pair != nil && p.Pair.State == "paired" {
		cs := make([]Container, 0, len(p.Pair.Containers))
		for _, c := range p.Pair.Containers {
			cs = append(cs, Container{Name: c.Name, State: c.State})
		}
		p.Old = OldServer{Checked: p.Pair.Peer.LastSeen, Reachable: true, Containers: cs, Source: "paired", Error: p.Pair.Error}
	} else {
		p.Old = s.oldServer()
		p.Old.Source = "ssh"
	}
	p.Host, _ = os.Hostname()
	if sc := s.pairing().Script; sc != "" {
		p.Script = sc
	}
	if i, ok := idx["verify"]; ok && p.Steps[i].Status == "done" {
		p.Verified = true
		p.Downtime = s.downtime()
	}
	s.planAndChecks(&p)
	if i, ok := idx["verify"]; !ok || (p.Steps[i].Status != "done" && p.Steps[i].Status != "failed") {
		p.Checks = []Check{} // from an earlier, undone or repeated verification
	}
	if p.Running {
		if req, ok := s.approvalRequest(); ok {
			p.Approval = &Approval{RunID: req.RunID, ID: req.ID, Word: approvalWords[req.ID], At: req.At}
		}
	}
	return p
}

// records reads a "kind<TAB>text" file of the state directory.
func (s *Server) records(name string, f func(kind, text string)) {
	b, err := tail(filepath.Join(s.state, name), 256<<10)
	if err != nil {
		return
	}
	for _, l := range strings.Split(string(b), "\n") {
		if k, t, ok := strings.Cut(l, "\t"); ok && t != "" {
			f(k, clean(t, 500))
		}
	}
}

func (s *Server) planAndChecks(p *Progress) {
	if _, err := os.Lstat(filepath.Join(s.state, "plan.tsv")); err == nil {
		p.Plan = &Plan{Stop: []string{}, Dump: []string{}, Start: []string{}}
		s.records("plan.tsv", func(k, t string) {
			switch k {
			case "stop":
				p.Plan.Stop = append(p.Plan.Stop, t)
			case "dump":
				p.Plan.Dump = append(p.Plan.Dump, t)
			case "start":
				p.Plan.Start = append(p.Plan.Start, t)
			case "warning":
				p.Plan.Warning = t
			case "manual":
				p.Manual = append(p.Manual, t)
			}
		})
	}
	if b, err := tail(filepath.Join(s.state, "manual-disable"), 64<<10); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				p.Manual = append(p.Manual, "disable this job on the old server by hand: "+clean(l, 400))
			}
		}
	}
	s.records("checks.tsv", func(k, t string) {
		if k == "ok" || k == "bad" || k == "skip" || k == "note" {
			p.Checks = append(p.Checks, Check{Result: k, Text: t})
		}
	})
	_, err := os.Lstat(filepath.Join(s.state, "jobs-enabled"))
	p.JobsEnabled = err == nil
}

func (s *Server) downtime() *Downtime {
	rd := func(f string) (int64, bool) {
		b, err := tail(filepath.Join(s.state, f), 32)
		if err != nil {
			return 0, false
		}
		n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		return n, err == nil && n > 0
	}
	a, ok1 := rd("downtime-start")
	b, ok2 := rd("downtime-end")
	if !ok1 || !ok2 || b < a {
		return nil
	}
	return &Downtime{Ms: b - a}
}

func (s *Server) running() bool {
	b, err := tail(filepath.Join(s.state, "run.pid"), 32)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

type pairing struct {
	OldSudo int    `json:"old_sudo"`
	Log     string `json:"log"`
	Script  string `json:"script"`
}

func (s *Server) pairing() pairing {
	var p pairing
	if b, err := tail(filepath.Join(s.state, "pairing.json"), 4096); err == nil {
		json.Unmarshal(b, &p)
	}
	return p
}

func (s *Server) logPath() string {
	lp := s.pairing().Log
	if lp == "" || !filepath.IsAbs(lp) || filepath.Clean(lp) != lp {
		return ""
	}
	return lp
}

var reName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// The only command ever run on the old server.
const listContainers = `docker ps -a --format '{{.Names}} {{.State}}'`

// oldServer asks the old server for its container states, at most every 8 s.
func (s *Server) oldServer() OldServer {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.oldAt) < 8*time.Second {
		return s.oldInfo
	}
	s.oldAt = time.Now()
	info := OldServer{Checked: time.Now().UTC().Format(time.RFC3339), Containers: []Container{}}
	wrapper := filepath.Join(s.state, "ssh-old")
	fi, err := os.Lstat(wrapper)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o022 != 0 {
		info.Error = "Not connected yet. The containers of the old server show up here after prepare."
		s.oldInfo = info
		return info
	}
	cmdline := listContainers
	if s.pairing().OldSudo == 1 {
		cmdline = "sudo -n " + cmdline
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, wrapper, cmdline)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + os.Getenv("HOME"), "LC_ALL=C"}
	out, err := cmd.Output()
	if err != nil {
		info.Error = "The old server did not answer over SSH."
		s.oldInfo = info
		return info
	}
	info.Reachable = true
	sc := bufio.NewScanner(strings.NewReader(string(out[:min(len(out), 1<<20)])))
	for sc.Scan() && len(info.Containers) < 300 {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && reName.MatchString(f[0]) {
			info.Containers = append(info.Containers, Container{Name: f[0], State: clean(f[1], 20)})
		}
	}
	s.oldInfo = info
	return info
}
