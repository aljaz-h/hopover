package rehearsal

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The kit itself must be safe to carry around: it parses, and the seed script
// refuses to do anything unless it is told the server is disposable.
func TestScriptsParse(t *testing.T) {
	for _, f := range []string{"seed-old.sh", "check-old.sh", "check-new.sh"} {
		if out, err := exec.Command("bash", "-n", f).CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", f, err, out)
		}
		if sc, err := exec.LookPath("shellcheck"); err == nil {
			if out, err := exec.Command(sc, "-S", "error", f).CombinedOutput(); err != nil {
				t.Errorf("shellcheck %s: %v\n%s", f, err, out)
			}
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

func TestSeedNeverUsesExternalServicesOrDeletes(t *testing.T) {
	b, _ := os.ReadFile("seed-old.sh")
	s := string(b)
	for _, bad := range []string{"rm -rf", "docker system prune", "mkfs", "dd if=", "curl -s http", "wget"} {
		if strings.Contains(s, bad) {
			t.Errorf("seed script contains %q", bad)
		}
	}
	if !strings.Contains(s, "127.0.0.1:81:81") {
		t.Error("the NPM admin UI must be published on localhost only")
	}
}
