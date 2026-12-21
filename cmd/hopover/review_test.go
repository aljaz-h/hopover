package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aljaz-h/hopover/internal/review"
)

func TestReviewEndToEnd(t *testing.T) {
	d := t.TempDir()
	root := filepath.Join(d, "root")
	os.MkdirAll(filepath.Join(root, "srv/app1"), 0o755)
	cfg := filepath.Join(root, "srv/app1/config.yml")
	os.WriteFile(cfg, []byte("public: https://app.old.example/\nupstream: OLDIP\nsecret_key: Canary-Zz9\n"), 0o640)

	rep := "../../testdata/golden/report.json"
	var r struct {
		GeneratedAt string `json:"generated_at"`
		Host        struct {
			Addresses []struct{ Address, Kind string } `json:"addresses"`
		} `json:"host"`
	}
	b, _ := os.ReadFile(rep)
	json.Unmarshal(b, &r)
	oldIP := ""
	for _, a := range r.Host.Addresses {
		if a.Kind == "public" && !strings.Contains(a.Address, ":") {
			oldIP = a.Address
		}
	}
	if oldIP == "" {
		t.Skip("fixture has no public IPv4")
	}
	os.WriteFile(cfg, []byte(strings.ReplaceAll(string(mustRead(t, cfg)), "OLDIP", oldIP)), 0o640)
	sel := filepath.Join(d, "sel.json")
	sb, _ := json.Marshal(map[string]any{"schema_version": 1, "report_generated_at": r.GeneratedAt, "selected": []string{"project:app1"}})
	os.WriteFile(sel, sb, 0o600)
	plan := filepath.Join(d, "plan.json")

	var so, se bytes.Buffer
	args := []string{"plan", "--report", rep, "--selection", sel, "--root", root, "--out", plan, "--new-ipv4", "198.51.100.7", "--domain", "old.example=new.example"}
	if code := reviewCmd(args, strings.NewReader(""), &so, &se); code != 0 {
		t.Fatalf("plan exit %d: %s", code, se.String())
	}
	if !strings.Contains(so.String(), "Nothing has been changed") || strings.Contains(so.String(), "Canary-Zz9") {
		t.Errorf("plan output:\n%s", so.String())
	}
	if !strings.Contains(string(mustRead(t, cfg)), oldIP) {
		t.Fatal("plan changed a file")
	}
	fi, _ := os.Stat(plan)
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("plan mode %v", fi.Mode().Perm())
	}
	// Missing --new-ipv4 is refused.
	so.Reset()
	se.Reset()
	if code := reviewCmd([]string{"plan", "--report", rep, "--selection", sel, "--root", root, "--out", plan + "2"}, strings.NewReader(""), &so, &se); code == 0 {
		t.Error("plan without a new IP accepted")
	}

	// Interactive: approve the first change only.
	so.Reset()
	se.Reset()
	if code := reviewCmd([]string{"apply", "--plan", plan}, strings.NewReader("y\nn\nn\n"), &so, &se); code != 0 {
		t.Fatalf("apply exit %d: %s %s", code, so.String(), se.String())
	}
	got := string(mustRead(t, cfg))
	if !strings.Contains(got, "https://app.new.example/") || !strings.Contains(got, "upstream: "+oldIP) {
		t.Errorf("only the first approved change should be applied:\n%s", got)
	}
	if !strings.Contains(got, "Canary-Zz9") {
		t.Error("secret line lost")
	}
	// Undo never looks under another root than the plan's own.
	so.Reset()
	se.Reset()
	if code := reviewCmd([]string{"undo", "--plan", plan, "--root", "/"}, strings.NewReader(""), &so, &se); code != 1 || !strings.Contains(se.String(), "plan was made for root") {
		t.Errorf("a different --root must be refused: %d %s", code, se.String())
	}
	if !strings.Contains(string(mustRead(t, cfg)), "app.new.example") {
		t.Error("the refused undo changed the file")
	}
	// Undo restores the original, using the plan's root without being told.
	so.Reset()
	if code := reviewCmd([]string{"undo", "--plan", plan}, strings.NewReader(""), &so, &se); code != 0 {
		t.Fatalf("undo exit %d: %s", code, so.String())
	}
	if !strings.Contains(string(mustRead(t, cfg)), "app.old.example") || !strings.Contains(string(mustRead(t, cfg)), oldIP) {
		t.Error("undo did not restore the file")
	}
	// A secret line can never be approved.
	so.Reset()
	if code := reviewCmd([]string{"apply", "--plan", plan, "--approve", "c999"}, strings.NewReader(""), &so, &se); code != 2 {
		t.Errorf("unknown id exit %d", code)
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestNPMCredentialsFileMustBePrivate(t *testing.T) {
	f := filepath.Join(t.TempDir(), "cred")
	os.WriteFile(f, []byte("a@b\npw\n"), 0o644)
	if _, err := npmClient("http://127.0.0.1:1", f); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("world-readable credentials accepted: %v", err)
	}
	if _, err := npmClient("http://example.com:81", f); err == nil {
		t.Error("non-loopback URL accepted")
	}
}

// A missing NPM login must be reported before the first question, not after the person has
// answered some of them (found in the first real-VM run).
func TestApplyChecksTheNPMLoginBeforeAskingAnything(t *testing.T) {
	d := t.TempDir()
	plan := filepath.Join(d, "plan.json")
	pj, _ := json.Marshal(map[string]any{
		"schema_version": review.SchemaVersion, "root": d, "npm_url": "http://127.0.0.1:1",
		"changes": []map[string]any{{"id": "c001", "kind": "npm", "reason": "ip", "npm_kind": "proxy-host", "npm_id": 1,
			"field": "forward_host", "before": "10.0.0.1", "after": "10.0.0.2", "applicable": true}},
	})
	os.WriteFile(plan, pj, 0o600)
	t.Setenv("HOPOVER_NPM_EMAIL", "")
	t.Setenv("HOPOVER_NPM_PASSWORD", "")
	var so, se bytes.Buffer
	code := reviewCmd([]string{"apply", "--plan", plan}, strings.NewReader("a\n"), &so, &se)
	if code != 1 || !strings.Contains(se.String(), "login needed") {
		t.Errorf("exit %d, stderr %q", code, se.String())
	}
	if strings.Contains(so.String(), "Apply this change?") {
		t.Errorf("a question was asked before the login was checked:\n%s", so.String())
	}
}
