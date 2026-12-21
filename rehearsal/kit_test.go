package rehearsal

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var scripts = []string{"seed-old.sh", "snapshot-old.sh", "check-old.sh", "check-new.sh", "interrupt-test.sh", "evidence.sh", "local-vms.sh", "pair-old.sh", "pair-new-start.sh", "pair-new-check.sh", "e2e/e2e.sh"}

// The kit itself must be safe to carry around: it parses, and the seed script
// refuses to do anything unless it is told the server is disposable.
func TestScriptsParse(t *testing.T) {
	for _, f := range scripts {
		if out, err := exec.Command("bash", "-n", f).CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", f, err, out)
		}
		if sc, err := exec.LookPath("shellcheck"); err == nil {
			if out, err := exec.Command(sc, "-S", "error", f).CombinedOutput(); err != nil {
				t.Errorf("shellcheck %s: %v\n%s", f, err, out)
			}
		}
		if fi, err := os.Stat(f); err != nil || fi.Mode().Perm()&0o100 == 0 {
			t.Errorf("%s is not executable", f)
		}
	}
}

func TestSeedRefusesWithoutFlag(t *testing.T) {
	for _, args := range [][]string{{}, {"--yes"}, {"--i-am-on-a-throwaway-server-please"}} {
		cmd := exec.Command("bash", append([]string{"seed-old.sh"}, args...)...)
		cmd.Env = []string{"PATH=/nonexistent"} // nothing it could install or start
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "disposable VPS") {
			t.Errorf("args %v: must refuse with an explanation, got %v\n%s", args, err, out)
		}
	}
	if _, err := os.Stat("/srv/rehearsal"); err == nil {
		t.Skip("/srv/rehearsal exists on this machine")
	}
}

// Nothing in the kit deletes data or reaches an external service, apart from the
// seed's own fresh /srv/rehearsal and the temporary file of the interrupt helper.
func TestKitNeverDeletesOrCallsOut(t *testing.T) {
	bad := []string{"rm -rf", "docker system prune", "docker rm ", "docker volume rm", "docker compose down", "mkfs", "dd if=", "curl -s http", "wget", "drop database", "DROP DATABASE", "truncate"}
	for _, f := range scripts {
		b, _ := os.ReadFile(f)
		txt := string(b)
		if f == "e2e/e2e.sh" {
			// The one deliberate reset of NEW's own migration state, behind the throwaway-server flag.
			if strings.Count(txt, "rm -rf") != 1 || !strings.Contains(txt, "rm -rf /var/lib/hopover migrate.sh") {
				t.Errorf("%s may only delete NEW's migration state with a single rm -rf /var/lib/hopover ...", f)
			}
			txt = strings.Replace(txt, "rm -rf /var/lib/hopover migrate.sh", "", 1)
		}
		for _, w := range bad {
			if strings.Contains(txt, w) {
				t.Errorf("%s contains %q", f, w)
			}
		}
	}
	b, _ := os.ReadFile("seed-old.sh")
	if !strings.Contains(string(b), "127.0.0.1:81:81") {
		t.Error("the NPM admin UI must be published on localhost only")
	}
}

// The checks need every value the seed records.
func TestSeedRecordsWhatTheChecksRead(t *testing.T) {
	seed, _ := os.ReadFile("seed-old.sh")
	var used = map[string]bool{}
	re := regexp.MustCompile(`\$\{?([A-Z][A-Z0-9_]{3,})\}?`)
	for _, f := range []string{"check-old.sh", "check-new.sh"} {
		b, _ := os.ReadFile(f)
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			used[m[1]] = true
		}
	}
	// Values that come from the seed (expected env) rather than from the check scripts or snapshots.
	for _, k := range []string{"SITE_SHA256", "BIG_SHA256", "PG_ITEMS_COUNT", "PG_ITEMS_SHA256", "SQLITE_ITEMS_COUNT", "SQLITE_ITEMS_SHA256", "CRON_SHA256", "CLEANUP_MODE", "CANARY_NOTE"} {
		if !used[k] {
			t.Errorf("no check reads %s", k)
		}
		if !strings.Contains(string(seed), k+"=") {
			t.Errorf("the seed does not record %s", k)
		}
	}
	snap, _ := os.ReadFile("snapshot-old.sh")
	for _, k := range []string{"OLD_PG_BEATS_BEFORE", "OLD_SQLITE_BEATS_BEFORE", "LATE_SHA256"} {
		if !strings.Contains(string(snap), k) {
			t.Errorf("snapshot does not record %s", k)
		}
	}
}

func TestCheckScriptsNeedTheirArguments(t *testing.T) {
	for _, c := range [][]string{{"check-new.sh"}, {"check-new.sh", "--after-rollback"}, {"check-old.sh", "--after-rollback"}} {
		out, err := exec.Command("bash", c...).CombinedOutput()
		if err == nil || !strings.Contains(string(out), "usage") && !strings.Contains(string(out), "expected env file") && !strings.Contains(string(out), "parameter") {
			t.Errorf("%v must refuse without arguments, got %v\n%s", c, err, out)
		}
	}
}

// ---- the interrupt helper, against a stand-in migrate.sh -----------------------------

const fakeMigrate = `#!/bin/bash
STATE="$HOPOVER_STATE"; mkdir -p "$STATE/done"
echo $$ >"$STATE/run.pid"
trap 'rm -f "$STATE/run.pid"' EXIT
CUR=""
sig() { trap - INT TERM; echo "$(date +%H:%M:%S) INTERRUPTED at step '$CUR'"; printf '%s\tfail\t%s\tinterrupted\n' "$(date -u +%FT%TZ)" "$CUR" >>"$STATE/events.log"; exit 130; }
trap sig INT TERM
step() {
  id=$1
  if [ -e "$STATE/done/$id" ]; then echo "$(date +%H:%M:%S) skip   $id (already done)"; return; fi
  CUR=$id; printf '%s\tstart\t%s\t\n' "$(date -u +%FT%TZ)" "$id" >>"$STATE/events.log"
  if [ "$id" = slow ] && [ ! -e "$STATE/blocked-once" ]; then : >"$STATE/blocked-once"; sleep 30; fi
  date >"$STATE/done/$id"; CUR=""
}
step first; step slow; step last
echo "$(date +%H:%M:%S) phase finished"
`

func interruptEnv(t *testing.T) (state, script string) {
	state = t.TempDir()
	script = filepath.Join(t.TempDir(), "migrate.sh")
	os.WriteFile(script, []byte(fakeMigrate), 0o755)
	os.WriteFile(filepath.Join(state, "steps.tsv"), []byte("first\tcopy\tx\nslow\tcopy\tx\nlast\tcopy\tx\n"), 0o600)
	os.WriteFile(filepath.Join(state, "events.log"), nil, 0o600)
	return
}

func runInterrupt(state string, args ...string) (string, error) {
	cmd := exec.Command("bash", append([]string{"interrupt-test.sh"}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOPOVER_STATE=" + state}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestInterruptHelperWithCtrlCAndKill(t *testing.T) {
	for _, sig := range []string{"INT", "TERM", "KILL"} {
		t.Run(sig, func(t *testing.T) {
			state, script := interruptEnv(t)
			out, err := runInterrupt(state, "--this-is-a-rehearsal", script, "copy", "slow", sig, "1")
			if err != nil || !strings.Contains(out, "interrupt test: ALL PASS") {
				t.Fatalf("%v\n%s", err, out)
			}
			for _, want := range []string{"is NOT recorded as done", "the same command finished the phase", "step 'slow' is now done", "were skipped"} {
				if !strings.Contains(out, want) {
					t.Errorf("output lacks %q:\n%s", want, out)
				}
			}
			if sig != "KILL" && !strings.Contains(out, "events.log") {
				t.Errorf("the failure event check did not run:\n%s", out)
			}
		})
	}
}

func TestInterruptHelperRefusals(t *testing.T) {
	state, script := interruptEnv(t)
	if out, err := runInterrupt(state, script, "copy", "slow"); err == nil || !strings.Contains(out, "--this-is-a-rehearsal") {
		t.Errorf("must refuse without the flag: %v\n%s", err, out)
	}
	if out, err := runInterrupt(state, "--this-is-a-rehearsal", script, "copy", "nonsense"); err == nil || !strings.Contains(out, "not a step of this migration") {
		t.Errorf("unknown step: %v\n%s", err, out)
	}
	if out, err := runInterrupt(state, "--this-is-a-rehearsal", script, "copy", "slow", "STOP"); err == nil || !strings.Contains(out, "signal must be") {
		t.Errorf("bad signal: %v\n%s", err, out)
	}
	os.MkdirAll(filepath.Join(state, "done"), 0o700)
	os.WriteFile(filepath.Join(state, "done", "slow"), nil, 0o600)
	if out, err := runInterrupt(state, "--this-is-a-rehearsal", script, "copy", "slow"); err == nil || !strings.Contains(out, "already done") {
		t.Errorf("done step: %v\n%s", err, out)
	}
}

// A script that does not clean up after an INT is reported as a failure by the helper.
func TestInterruptHelperReportsABadScript(t *testing.T) {
	state, _ := interruptEnv(t)
	bad := filepath.Join(t.TempDir(), "migrate.sh")
	// records the step as done before the slow part and never says INTERRUPTED
	os.WriteFile(bad, []byte(`#!/bin/bash
STATE="$HOPOVER_STATE"; mkdir -p "$STATE/done"
printf 'x\tstart\tslow\t\n' >>"$STATE/events.log"
date >"$STATE/done/slow"; [ -e "$STATE/again" ] || { : >"$STATE/again"; sleep 30; }
`), 0o755)
	out, err := runInterrupt(state, "--this-is-a-rehearsal", bad, "copy", "slow", "INT", "1")
	if err == nil || !strings.Contains(out, "FAIL") {
		t.Errorf("a script that records an interrupted step as done must fail the test: %v\n%s", err, out)
	}
}

func TestEvidenceRefusesWhenACanaryAppears(t *testing.T) {
	state := t.TempDir()
	os.WriteFile(filepath.Join(state, "events.log"), []byte("t\tstart\tcopy\tpassword CanarySecretValue123\n"), 0o600)
	can := filepath.Join(t.TempDir(), "canaries.txt")
	os.WriteFile(can, []byte("CanarySecretValue123\nother\n"), 0o600)
	run := func(canaries string) (string, error) {
		cmd := exec.Command("bash", "evidence.sh", canaries)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOPOVER_STATE=" + state, "HOPOVER_LOG=" + filepath.Join(state, "none.log")}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := run(can)
	if err == nil || !strings.Contains(out, "REFUSED") || strings.Contains(out, "CanarySecretValue123\nother") {
		t.Errorf("must refuse: %v\n%s", err, out)
	}
	if strings.Contains(strings.ReplaceAll(out, "REFUSED: a canary secret appears", ""), "events.log\n") {
		t.Error("the evidence was printed despite the canary")
	}
	os.WriteFile(filepath.Join(state, "events.log"), []byte("t\tstart\tcopy\tfine\n"), 0o600)
	out, err = run(can)
	if err != nil || !strings.Contains(out, "== events.log") || !strings.Contains(out, "fine") {
		t.Errorf("clean evidence must print: %v\n%s", err, out)
	}
}

// The browser script is JavaScript: at least make sure it parses, and that the orchestrator refuses
// to run without the throwaway-server flag.
func TestE2EKit(t *testing.T) {
	if node, err := exec.LookPath("node"); err == nil {
		if out, err := exec.Command(node, "--check", "e2e/gui.js").CombinedOutput(); err != nil {
			t.Errorf("gui.js: %v\n%s", err, out)
		}
	}
	out, err := exec.Command("bash", "e2e/e2e.sh").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "throwaway") {
		t.Errorf("e2e.sh must refuse without --i-am-on-a-throwaway-server: %v\n%s", err, out)
	}
}

// An apostrophe inside "${VAR:?message}" opens a quote in some bash versions and swallows the lines
// up to the next apostrophe; the script still parsed, and a variable defined further down silently
// stayed unset ("NEW_IP: unbound variable", found in the first browser-driven VM run).
func TestNoApostropheInsideParameterExpansionMessages(t *testing.T) {
	re := regexp.MustCompile(`\$\{[A-Za-z_0-9]+:?[?=+-][^}\n]*'[^}\n]*\}`)
	for _, f := range scripts {
		b, _ := os.ReadFile(f)
		if m := re.Find(b); m != nil {
			t.Errorf("%s: an apostrophe inside a parameter expansion: %s", f, m)
		}
	}
}
