package review

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAPartialUndoForgetsOnlyWhatIsBack(t *testing.T) {
	root := t.TempDir()
	rec := filepath.Join(t.TempDir(), "applied.json")
	p := &Plan{SchemaVersion: 1, Root: root}
	for i, f := range []string{"/a.env", "/b.env"} {
		os.WriteFile(filepath.Join(root, f), []byte("H=old"), 0o600)
		p.Changes = append(p.Changes, Change{ID: []string{"c001", "c002"}[i], Kind: "file", File: f, Line: 1, Before: raw("H=old"), After: raw("H=new"), Applicable: true})
	}
	if r, err := Apply(p, []string{"c001", "c002"}, nil, rec); err != nil || len(r.Applied) != 2 {
		t.Fatal(r, err)
	}
	os.WriteFile(filepath.Join(root, "b.env"), []byte("H=mine"), 0o600)
	if done, errs := Undo(root, nil, rec); len(done) != 1 || len(errs) != 1 {
		t.Fatal(done, errs)
	}
	if ids := AppliedIDs(rec); len(ids) != 1 || ids[0] != "c002" {
		t.Errorf("still recorded: %v, want only the file that was not restored", ids)
	}
	if done, errs := Undo(root, nil, rec); len(done) != 0 || len(errs) != 1 {
		t.Errorf("a second undo trips over the restored file: %v %v", done, errs)
	}
}

func TestChangesOverwrittenByASecondCutoverAreForgotten(t *testing.T) {
	d := t.TempDir()
	rec, mark := filepath.Join(d, "applied.json"), filepath.Join(d, "cut-final-sync")
	os.WriteFile(rec, []byte(`{"schema_version":1,"files":[{"path":"/a","change_ids":["c001"]}]}`), 0o600)
	os.WriteFile(mark, nil, 0o600)
	now := time.Now()
	os.Chtimes(mark, now, now.Add(-time.Minute))
	ForgetOverwritten(rec, mark)
	if len(AppliedIDs(rec)) != 1 {
		t.Error("applied after the final copy: must stay")
	}
	os.Chtimes(mark, now, now.Add(time.Minute))
	ForgetOverwritten(rec, mark)
	if len(AppliedIDs(rec)) != 0 {
		t.Error("the final copy replaced the file, but the change is still shown as applied")
	}
}
