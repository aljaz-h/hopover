package migrate

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aljaz-h/hopover/internal/report"
)

// noContainers is what a scan without access to Docker writes: projects, but nothing running.
func noContainers(r *report.Report) {
	for i := range r.ComposeProjects {
		r.ComposeProjects[i].State = "stopped"
		for j := range r.ComposeProjects[i].Services {
			r.ComposeProjects[i].Services[j].Containers = nil
		}
	}
	for i := range r.Databases.Postgres {
		r.Databases.Postgres[i].Running = false
	}
}

func readState(t *testing.T, h *harness, f string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.state, f))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestVerificationIsRefusedWhenNoSelectedAppWasStarted(t *testing.T) {
	r := load(t)
	noContainers(r)
	res := mk(t, r, goldenSel)
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "sudo hopover scan") {
		t.Fatalf("generate must warn: %q", res.Warnings)
	}
	h := newHarness(t)
	h.script(res)
	h.readyForCutover()
	out, err := h.run("", "cutover", "--yes")
	if err == nil || strings.Contains(out, "verification passed") {
		t.Fatalf("a run that started nothing must not verify:\n%s", out)
	}
	if i, j := strings.Index(out, "WARNING: no app will be started"), strings.Index(out, "start  cut-"); i < 0 || i > j {
		t.Errorf("the warning must come before anything happens:\n%s", out)
	}
	if !strings.Contains(h.events(), "\tfail\tverify\t") || strings.Contains(h.events(), "\tdone\tverify") {
		t.Error("verify must be recorded as failed")
	}
	if !strings.HasPrefix(readState(t, h, "checks.tsv"), "bad\tno app will be") || !strings.Contains(readState(t, h, "plan.tsv"), "warning\tno app will be") {
		t.Error("the page must be told")
	}
}

func TestVerificationResultsAndPlanAreWrittenForThePage(t *testing.T) {
	h := newHarness(t)
	res := mk(t, load(t), goldenSel)
	if len(res.Warnings) != 0 {
		t.Fatalf("unexpected warnings %q", res.Warnings)
	}
	h.script(res)
	h.readyForCutover()
	plan := readState(t, h, "plan.tsv")
	for _, s := range []string{"stop\tapp1-web-1\n", "stop\tapp1-db-1\n", "dump\tapp1-db-1\n", "start\tapp1/web\n", "manual\tcontainer \"legacy-redis\""} {
		if !strings.Contains(plan, s) {
			t.Errorf("plan lacks %q:\n%s", s, plan)
		}
	}
	if out, err := h.run("", "cutover", "--yes"); err != nil || !strings.Contains(out, `MANUAL: container "legacy-redis"`) {
		t.Fatalf("cutover (the checklist must name every manual item): %v\n%s", err, out)
	}
	checks := readState(t, h, "checks.tsv")
	if !strings.Contains(checks, "ok\tapp1/web is running\n") {
		t.Errorf("checks:\n%s", checks)
	}
	// The harness has no such database files: they were not checked, and that is said.
	if !strings.Contains(checks, "skip\tSQLite /srv/app1/data/app.db") || strings.Contains(checks, "bad\t") {
		t.Errorf("an unchecked database must be reported as not checked:\n%s", checks)
	}
	// Verifying again replaces the results instead of adding to them.
	if out, err := h.run("", "verify"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if again := readState(t, h, "checks.tsv"); again != checks {
		t.Errorf("results piled up:\n%s", again)
	}
	h.run("yes\n", "rollback-old")
	if _, err := os.Stat(filepath.Join(h.state, "checks.tsv")); err == nil {
		t.Error("rollback must clear the results")
	}
}
