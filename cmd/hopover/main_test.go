package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixtureRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(root, "etc"), 0o755))
	must(os.WriteFile(filepath.Join(root, "etc/os-release"), []byte("ID=debian\nVERSION_ID=12\nPRETTY_NAME=\"Debian 12\"\n"), 0o644))
	must(os.MkdirAll(filepath.Join(root, "srv/app"), 0o755))
	must(os.WriteFile(filepath.Join(root, "srv/app/compose.yaml"), []byte("services:\n  web:\n    image: nginx:1.27\n    environment:\n      SECRET_KEY: CanaryCliSecret1234\n"), 0o644))
	return root
}

func TestScanCommandWritesPrivateReportAndSummary(t *testing.T) {
	root := fixtureRoot(t)
	out := filepath.Join(t.TempDir(), "report.json")
	var stdout, stderr bytes.Buffer
	code := run([]string{"scan", "--root", root, "--out", out}, &stdout, &stderr)
	if code != 2 { // a copy of a system is a partial scan by design
		t.Fatalf("exit code = %d, stderr: %s", code, stderr.String())
	}
	st, err := os.Stat(out)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("report mode = %v err %v", st.Mode(), err)
	}
	var rep map[string]any
	b, _ := os.ReadFile(out)
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if rep["schema_version"].(float64) != 1 || rep["scan"].(map[string]any)["live"].(bool) {
		t.Errorf("report header: %v", rep["scan"])
	}
	for _, s := range []string{string(b), stdout.String(), stderr.String()} {
		if strings.Contains(s, "CanaryCliSecret") {
			t.Error("secret leaked")
		}
	}
	if !strings.Contains(stdout.String(), "Compose projects (1)") || !strings.Contains(stdout.String(), "PARTIAL SCAN") || !strings.Contains(stdout.String(), "no commands were run") {
		t.Errorf("summary:\n%s", stdout.String())
	}
}

func TestScanFormatJSONAndNoFile(t *testing.T) {
	root := fixtureRoot(t)
	dir := t.TempDir()
	wd, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(wd)
	var stdout, stderr bytes.Buffer
	run([]string{"scan", "--root", root, "--out", "-", "--format", "json"}, &stdout, &stderr)
	var rep map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("stdout is not JSON: %v", err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("--out - must not create files: %v", ents)
	}
}

func TestReportRefusesSymlinkOutput(t *testing.T) {
	root := fixtureRoot(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	os.WriteFile(target, []byte("keep"), 0o644)
	link := filepath.Join(dir, "report.json")
	os.Symlink(target, link)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"scan", "--root", root, "--out", link}, &stdout, &stderr); code != 1 {
		t.Errorf("exit code = %d", code)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Error("the symlink target was overwritten")
	}
}

func TestCommandsAndFlagErrors(t *testing.T) {
	var o, e bytes.Buffer
	if run(nil, &o, &e) != 1 || !strings.Contains(e.String(), "Usage") {
		t.Error("no args")
	}
	o.Reset()
	if run([]string{"allowlist"}, &o, &e) != 0 || !strings.Contains(o.String(), "docker inspect --type container") {
		t.Errorf("allowlist output:\n%s", o.String())
	}
	if run([]string{"scan", "--format", "xml"}, &o, &e) != 1 {
		t.Error("bad format accepted")
	}
	if run([]string{"scan", "--root", "relative"}, &o, &e) != 1 {
		t.Error("relative root accepted")
	}
	if run([]string{"frobnicate"}, &o, &e) != 1 {
		t.Error("unknown command accepted")
	}
	o.Reset()
	if run([]string{"version"}, &o, &e) != 0 || !strings.HasPrefix(o.String(), "hopover ") {
		t.Errorf("version: %q", o.String())
	}
}
