package review

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func editPlan(t *testing.T) (*Plan, string) {
	t.Helper()
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "srv"), 0o755)
	yml := "services:\n  web:\n    environment:\n      HOST: 203.0.113.9\n    image: nginx\n"
	os.WriteFile(filepath.Join(root, "srv", "docker-compose.yml"), []byte(yml), 0o644)
	os.WriteFile(filepath.Join(root, "srv", "app.conf"), []byte("upstream 203.0.113.9\n"), 0o644)
	os.WriteFile(filepath.Join(root, "srv", ".env"), []byte("API_TOKEN=abcDEF1234567890abcDEF\nHOST=203.0.113.9\n"), 0o600)
	p := &Plan{Root: root, Changes: []Change{
		{ID: "c001", Kind: "file", File: "/srv/docker-compose.yml", Line: 4, Applicable: true, Before: raw("      HOST: 203.0.113.9"), After: raw("      HOST: 198.51.100.7")},
		{ID: "c002", Kind: "file", File: "/srv/app.conf", Line: 1, Applicable: true, Before: raw("upstream 203.0.113.9"), After: raw("upstream 198.51.100.7")},
		{ID: "c003", Kind: "file", File: "/srv/.env", Line: 1, Applicable: false, Manual: "this line holds a secret", Before: raw("[line hidden]"), After: raw("[line hidden]")},
		{ID: "c004", Kind: "npm", NPMKind: "proxy-host", NPMID: 1, Field: "forward_host", Name: "a", Applicable: true, Before: raw("203.0.113.9"), After: raw("198.51.100.7")},
		{ID: "c005", Kind: "npm", NPMKind: "proxy-host", NPMID: 1, Field: "domain_names", Name: "a", Applicable: true, Before: raw([]string{"a.example"}), After: raw([]string{"b.example"})},
	}}
	return p, root
}

func TestEditAcceptsPlainReplacementAndLeavesTheOriginalPlanAlone(t *testing.T) {
	p, _ := editPlan(t)
	e, err := p.Edited(map[string]string{"c002": "upstream 198.51.100.8", "c004": "new.internal"})
	if err != nil {
		t.Fatal(err)
	}
	var got string
	if string(e.Changes[1].After) != `"upstream 198.51.100.8"` || string(e.Changes[3].After) != `"new.internal"` {
		t.Errorf("edits not applied: %s %s", e.Changes[1].After, e.Changes[3].After)
	}
	got = string(p.Changes[1].After)
	if got != `"upstream 198.51.100.7"` {
		t.Errorf("the saved plan was changed: %s", got)
	}
	// What an edit may not change.
	if e.Changes[1].File != "/srv/app.conf" || e.Changes[1].Line != 1 {
		t.Error("an edit must not move a change to another file or line")
	}
}

func TestEditRefusesSecretsMultilineEmptyAndUnknown(t *testing.T) {
	p, _ := editPlan(t)
	cases := map[string]map[string]string{
		"a line that holds a secret":      {"c003": "HOST=1.2.3.4"},
		"a secret-looking replacement":    {"c002": "password=hunter2hunter2"},
		"a key with a high-entropy value": {"c002": "upstream xK9fQ2mZp7LwR4vB8nTa6YcD1sEg"},
		"two lines":                       {"c002": "a\nb"},
		"an empty value":                  {"c002": ""},
		"a NUL":                           {"c002": "a\x00b"},
		"a huge value":                    {"c002": strings.Repeat("a ", MaxEditLen)},
		"an unknown change":               {"c999": "x"},
		"a list value in NPM":             {"c005": "b.example"},
	}
	for name, ed := range cases {
		if _, err := p.Edited(ed); err == nil {
			t.Errorf("%s must be refused", name)
		}
	}
}

func TestEditedYAMLMustStillParse(t *testing.T) {
	p, _ := editPlan(t)
	if _, err := p.Edited(map[string]string{"c001": "      HOST: [198.51.100.7"}); err == nil || !strings.Contains(err.Error(), "YAML") {
		t.Errorf("broken YAML must be refused, got %v", err)
	}
	if _, err := p.Edited(map[string]string{"c001": "      HOST: 198.51.100.9"}); err != nil {
		t.Errorf("valid YAML must be accepted: %v", err)
	}
	// Not YAML: no parse check.
	if _, err := p.Edited(map[string]string{"c002": "upstream [oops"}); err != nil {
		t.Errorf("other files are not parsed: %v", err)
	}
}

func TestApplyRefusesToBreakYAMLEvenWithoutAnEdit(t *testing.T) {
	p, root := editPlan(t)
	p.Changes[0].After = raw("      HOST: [198.51.100.7")
	file := filepath.Join(root, "srv", "docker-compose.yml")
	before, _ := os.ReadFile(file)
	res, err := Apply(p, []string{"c001"}, nil, filepath.Join(root, "applied.json"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed["c001"] == nil || !strings.Contains(res.Failed["c001"].Error(), "YAML") {
		t.Errorf("must be refused: %+v", res)
	}
	if after, _ := os.ReadFile(file); string(after) != string(before) {
		t.Error("the file must be untouched")
	}
	if _, err := os.Stat(file + ".hopover-bak"); err == nil {
		t.Error("no backup is needed when nothing was written")
	}
}

func TestAppliedIDsAndUndoClearsTheRecord(t *testing.T) {
	p, root := editPlan(t)
	rec := filepath.Join(root, "applied.json")
	res, err := Apply(p, []string{"c001", "c002"}, nil, rec)
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("%v %+v", err, res)
	}
	if ids := AppliedIDs(rec); len(ids) != 2 {
		t.Errorf("applied ids: %v", ids)
	}
	if _, errs := Undo(root, nil, rec); len(errs) != 0 {
		t.Fatalf("undo: %v", errs)
	}
	if ids := AppliedIDs(rec); len(ids) != 0 {
		t.Errorf("after undo nothing is applied: %v", ids)
	}
	b, _ := os.ReadFile(filepath.Join(root, "srv", "app.conf"))
	if string(b) != "upstream 203.0.113.9\n" {
		t.Errorf("not restored: %q", b)
	}
}
