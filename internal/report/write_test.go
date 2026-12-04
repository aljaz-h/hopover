package report

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteAtomic(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "r.json")
	if err := WriteAtomic(p, &Report{SchemaVersion: 1, ToolVersion: "one"}); err != nil {
		t.Fatal(err)
	}
	if err := WriteAtomic(p, &Report{SchemaVersion: 1, ToolVersion: "two"}); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	if es, _ := os.ReadDir(d); len(es) != 1 {
		t.Errorf("temp files left behind: %v", es)
	}
	// A symlink target is replaced, never followed.
	victim := filepath.Join(d, "victim")
	os.WriteFile(victim, []byte("keep"), 0o600)
	link := filepath.Join(d, "link.json")
	os.Symlink(victim, link)
	if err := WriteAtomic(link, &Report{}); err == nil {
		t.Error("wrote through a symlink")
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Error("symlink target modified")
	}
}
