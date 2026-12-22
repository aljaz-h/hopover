package ui

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aljaz-h/hopover/internal/report"
)

func stopAll(r *report.Report) {
	for i := range r.ComposeProjects {
		r.ComposeProjects[i].State = "stopped"
		for j := range r.ComposeProjects[i].Services {
			r.ComposeProjects[i].Services[j].Containers = nil
		}
	}
	for i := range r.UnmanagedContainers {
		r.UnmanagedContainers[i].State = "exited"
	}
}

// The bug from the rehearsal on real VMs: a rescan that cannot see Docker replaced a good report.
func TestAScanThatLostTheContainersDoesNotReplaceTheReport(t *testing.T) {
	for name, mut := range map[string]func(*report.Report){
		"no docker":       func(r *report.Report) { stopAll(r); r.Host.Docker.Available = false },
		"nothing running": stopAll,
	} {
		e := newEnv(t, nil, false)
		e.scanFn = func(context.Context) (*report.Report, error) { n := golden(t); mut(n); return n, nil }
		e.login()
		disk, _ := os.ReadFile(e.srv.o.ReportPath)
		e.do("POST", "/api/scan", map[string]any{"selected": e.state().Selected}, nil)
		st := e.state()
		for i := 0; i < 200 && st.Scan.State == "running"; i++ {
			time.Sleep(10 * time.Millisecond)
			st = e.state()
		}
		after, _ := os.ReadFile(e.srv.o.ReportPath)
		if st.Scan.State != "failed" || !strings.Contains(st.Scan.Error, "scan again") || !bytes.Equal(disk, after) {
			t.Errorf("%s: %+v, report changed: %v", name, st.Scan, !bytes.Equal(disk, after))
		}
	}
	// A server where nothing ran before may still scan.
	r := golden(t)
	stopAll(r)
	if err := lostContainers(r, r); err != nil {
		t.Error(err)
	}
}

func TestThePageSaysWhyScanAgainIsOffAndWhenNothingRuns(t *testing.T) {
	e := newEnv(t, stopAll, true)
	e.srv.o.ScanOff, e.srv.o.Sudo = "start it with sudo", true
	e.srv.scanReason = e.srv.scanDisabled()
	e.login()
	st := e.state()
	if st.Scan.Enabled || st.Scan.DisabledReason != "start it with sudo" || !st.Result.NothingRunning {
		t.Errorf("%+v nothing running: %v", st.Scan, st.Result.NothingRunning)
	}
	if cmd, _ := e.srv.nextCommand(); !strings.HasPrefix(cmd, "sudo ./hopover generate") {
		t.Error(cmd)
	}
	ok := newEnv(t, nil, true)
	ok.login()
	if ok.state().Result.NothingRunning {
		t.Error("the normal report has running apps")
	}
}
