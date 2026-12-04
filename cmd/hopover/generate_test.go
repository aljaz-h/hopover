package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerateCommand(t *testing.T) {
	d := t.TempDir()
	rep := "../../testdata/golden/report.json"
	var r struct {
		GeneratedAt string `json:"generated_at"`
	}
	b, _ := os.ReadFile(rep)
	json.Unmarshal(b, &r)
	sel := filepath.Join(d, "sel.json")
	sb, _ := json.Marshal(map[string]any{"schema_version": 1, "report_generated_at": r.GeneratedAt,
		"selected": []string{"project:whoami", "volume:stopped_data", "project:stopped"}})
	os.WriteFile(sel, sb, 0o600)
	out := filepath.Join(d, "m.sh")
	fp := "SHA256:" + strings.Repeat("A", 43)
	var so, se bytes.Buffer
	if code := run([]string{"generate", "--report", rep, "--selection", sel, "--out", out, "--old-host", "10.0.0.5", "--old-host-fingerprint", fp}, &so, &se); code != 0 {
		t.Fatalf("exit %d: %s", code, se.String())
	}
	fi, err := os.Stat(out)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("script missing or wrong mode: %v", err)
	}
	if !strings.Contains(so.String(), "has not been run") {
		t.Errorf("output: %s", so.String())
	}
	// Missing fingerprint, and a selection from another scan, are refused.
	if code := run([]string{"generate", "--report", rep, "--selection", sel, "--old-host", "10.0.0.5"}, &so, &se); code == 0 {
		t.Error("missing fingerprint accepted")
	}
	sb, _ = json.Marshal(map[string]any{"schema_version": 1, "report_generated_at": "other", "selected": []string{"project:stopped"}})
	os.WriteFile(sel, sb, 0o600)
	if code := run([]string{"generate", "--report", rep, "--selection", sel, "--out", out, "--old-host", "10.0.0.5", "--old-host-fingerprint", fp}, &so, &se); code == 0 {
		t.Error("selection from another scan accepted")
	}
}
