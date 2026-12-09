package review

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// MaxEditLen bounds a replacement typed by a person.
const MaxEditLen = 2048

// isYAML reports whether a path names a YAML file.
func isYAML(p string) bool {
	e := strings.ToLower(filepath.Ext(p))
	return e == ".yml" || e == ".yaml"
}

// parsesAsYAML reports whether b is one or more valid YAML documents.
func parsesAsYAML(b []byte) error {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	for {
		var v any
		err := dec.Decode(&v)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// checkYAMLStillParses refuses a change that would turn a valid YAML file into an invalid one.
// A file that was already invalid is not judged: the change cannot make it worse.
func checkYAMLStillParses(path string, before, after []byte) error {
	if !isYAML(path) {
		return nil
	}
	if parsesAsYAML(before) != nil {
		return nil
	}
	if err := parsesAsYAML(after); err != nil {
		return fmt.Errorf("%s would no longer be valid YAML after this change (%v); nothing was written", path, firstLine(err.Error()))
	}
	return nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// checkReplacement is what a typed replacement must satisfy: one line of plain text, no
// secret-looking content, not absurdly long.
func checkReplacement(text string) error {
	switch {
	case text == "":
		return errors.New("the replacement is empty")
	case len(text) > MaxEditLen:
		return fmt.Errorf("the replacement is longer than %d characters", MaxEditLen)
	case strings.ContainsAny(text, "\r\n\x00"):
		return errors.New("the replacement must be a single line")
	case looksSecret(text):
		return errors.New("the replacement looks like it contains a secret; Hopover never handles secrets, so edit that value by hand")
	}
	return nil
}

// Edited returns a copy of the plan in which the given changes carry the person's own
// replacement text instead of the proposed one. Only replacement text can be edited: never
// which file, line or field a change touches, and never a line that holds a secret. A
// replacement in a YAML file must leave the file valid YAML.
func (p *Plan) Edited(edits map[string]string) (*Plan, error) {
	if len(edits) == 0 {
		return p, nil
	}
	cp := *p
	cp.Changes = append([]Change(nil), p.Changes...)
	seen := map[string]bool{}
	for i := range cp.Changes {
		c := &cp.Changes[i]
		text, ok := edits[c.ID]
		if !ok {
			continue
		}
		seen[c.ID] = true
		if !c.Applicable {
			return nil, fmt.Errorf("%s: %s", c.ID, c.Manual)
		}
		if err := checkReplacement(text); err != nil {
			return nil, fmt.Errorf("%s: %w", c.ID, err)
		}
		switch c.Kind {
		case "file":
			var before string
			if json.Unmarshal(c.Before, &before) != nil {
				return nil, fmt.Errorf("%s: bad change record", c.ID)
			}
			if looksSecret(before) {
				return nil, fmt.Errorf("%s: this line holds a secret and cannot be edited here", c.ID)
			}
			if isYAML(c.File) {
				real, err := resolveIn(p.Root, c.File)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", c.ID, err)
				}
				orig, err := os.ReadFile(real)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", c.ID, err)
				}
				lines := strings.Split(string(orig), "\n")
				if c.Line < 1 || c.Line > len(lines) || lines[c.Line-1] != before {
					return nil, fmt.Errorf("%s: line %d of %s changed since the plan was made; check again", c.ID, c.Line, c.File)
				}
				lines[c.Line-1] = text
				if err := checkYAMLStillParses(c.File, orig, []byte(strings.Join(lines, "\n"))); err != nil {
					return nil, fmt.Errorf("%s: %w", c.ID, err)
				}
			}
			c.After = raw(text)
		case "npm":
			var s string
			if json.Unmarshal(c.After, &s) != nil {
				return nil, fmt.Errorf("%s: only a single text value can be edited here; change this one in Nginx Proxy Manager", c.ID)
			}
			c.After = raw(text)
		default:
			return nil, fmt.Errorf("%s: this kind of change cannot be edited", c.ID)
		}
	}
	for id := range edits {
		if !seen[id] {
			return nil, fmt.Errorf("%s: no such change in the plan", id)
		}
	}
	return &cp, nil
}

// AppliedIDs lists the change ids recorded as applied (and not yet undone).
func AppliedIDs(appliedFile string) []string {
	a, err := loadApplied(appliedFile)
	if err != nil {
		return nil
	}
	var ids []string
	for _, f := range a.Files {
		ids = append(ids, f.ChangeIDs...)
	}
	for _, c := range a.NPM {
		ids = append(ids, c.ID)
	}
	return ids
}

// NextID is the number the next plan should start at: one past the highest change id that is
// still recorded as applied, or 1.
func NextID(appliedFile string) int {
	n := 0
	for _, id := range AppliedIDs(appliedFile) {
		var v int
		if _, err := fmt.Sscanf(id, "c%d", &v); err == nil && v > n {
			n = v
		}
	}
	return n + 1
}
