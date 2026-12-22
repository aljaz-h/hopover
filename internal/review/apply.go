package review

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Applied records what was changed so it can be undone.
type Applied struct {
	SchemaVersion int           `json:"schema_version"`
	Files         []AppliedFile `json:"files"`
	NPM           []Change      `json:"npm"`
}

type AppliedFile struct {
	Path      string   `json:"path"`
	Backup    string   `json:"backup"`
	SHA256    string   `json:"sha256_after"`
	ChangeIDs []string `json:"change_ids"`
}

func writeFile0600(file string, b []byte) error {
	if fi, err := os.Lstat(file); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("%s exists and is not a regular file", file)
	}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, fs.FileMode(0o600))
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// resolveIn maps a host path to a real path under root, refusing symlinks in
// the final component and anything that escapes root.
func resolveIn(root, p string) (string, error) {
	if !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return "", fmt.Errorf("bad path %q", p)
	}
	full := filepath.Join(root, p)
	fi, err := os.Lstat(full)
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file (symlinks are not followed)", p)
	}
	realDir, err := filepath.EvalSymlinks(filepath.Dir(full))
	if err != nil {
		return "", err
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	if !within(realRoot, realDir) {
		return "", fmt.Errorf("%s resolves outside %s", p, root)
	}
	return filepath.Join(realDir, filepath.Base(full)), nil
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// Result of Apply.
type Result struct {
	Applied []string
	Failed  map[string]error
}

// Apply performs the approved changes (ids). A change whose current value no
// longer equals its recorded "before" is refused. Files are backed up once
// (name.hopover-bak, same mode) and replaced atomically; Nginx Proxy Manager
// objects are patched field by field and re-read to verify. The record needed
// for Undo is written to appliedFile.
func Apply(p *Plan, ids []string, api NPM, appliedFile string) (*Result, error) {
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	res := &Result{Failed: map[string]error{}}
	var chosen []Change
	for _, c := range p.Changes {
		if !want[c.ID] {
			continue
		}
		delete(want, c.ID)
		if !c.Applicable {
			res.Failed[c.ID] = fmt.Errorf("not applied automatically: %s", c.Manual)
			continue
		}
		chosen = append(chosen, c)
	}
	for id := range want {
		res.Failed[id] = errors.New("no such change in the plan")
	}
	rec := Applied{SchemaVersion: SchemaVersion}
	if old, err := loadApplied(appliedFile); err == nil {
		rec = *old
	}

	byFile := map[string][]Change{}
	for _, c := range chosen {
		if c.Kind == "file" {
			byFile[c.File] = append(byFile[c.File], c)
		}
	}
	files := make([]string, 0, len(byFile))
	for f := range byFile {
		files = append(files, f)
	}
	sort.Strings(files)
	for _, f := range files {
		recIdx := -1
		for i := range rec.Files {
			if rec.Files[i].Path == f {
				recIdx = i
			}
		}
		af, err := applyFile(p.Root, f, byFile[f], recIdx >= 0)
		if err != nil {
			for _, c := range byFile[f] {
				res.Failed[c.ID] = err
			}
			continue
		}
		if recIdx >= 0 {
			// the same file again: one entry per file, with the first backup (the true original),
			// the newest hash and every change id, so Undo can restore it in one step
			e := &rec.Files[recIdx]
			e.SHA256 = af.SHA256
			e.ChangeIDs = append(e.ChangeIDs, af.ChangeIDs...)
		} else {
			rec.Files = append(rec.Files, *af)
		}
		res.Applied = append(res.Applied, af.ChangeIDs...)
		if err := saveApplied(appliedFile, &rec); err != nil {
			return res, err
		}
	}
	for _, c := range chosen {
		if c.Kind != "npm" {
			continue
		}
		if api == nil {
			res.Failed[c.ID] = errors.New("needs the Nginx Proxy Manager API (--npm-url and credentials)")
			continue
		}
		if err := applyNPM(api, c); err != nil {
			res.Failed[c.ID] = err
			continue
		}
		rec.NPM = append(rec.NPM, c)
		res.Applied = append(res.Applied, c.ID)
		if err := saveApplied(appliedFile, &rec); err != nil {
			return res, err
		}
	}
	sort.Strings(res.Applied)
	return res, nil
}

// applyFile changes one file. haveRecord says this file was already changed by Hopover and its
// backup is the true original; without a record, any backup that exists is stale (left by an
// earlier apply) and is set aside instead of being trusted.
func applyFile(root, hostPath string, changes []Change, haveRecord bool) (*AppliedFile, error) {
	real, err := resolveIn(root, hostPath)
	if err != nil {
		return nil, err
	}
	fi, err := os.Lstat(real)
	if err != nil {
		return nil, err
	}
	orig, err := os.ReadFile(real)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(orig), "\n")
	for _, c := range changes {
		var before, after string
		if json.Unmarshal(c.Before, &before) != nil || json.Unmarshal(c.After, &after) != nil {
			return nil, fmt.Errorf("%s: bad change record", c.ID)
		}
		if c.Line < 1 || c.Line > len(lines) || lines[c.Line-1] != before {
			return nil, fmt.Errorf("%s: line %d of %s changed since the plan was made; nothing was written, run the plan again", c.ID, c.Line, hostPath)
		}
		lines[c.Line-1] = after
	}
	out := []byte(strings.Join(lines, "\n"))
	if err := checkYAMLStillParses(hostPath, orig, out); err != nil {
		return nil, err
	}

	backup := real + ".hopover-bak"
	if !haveRecord {
		if _, err := os.Lstat(backup); err == nil {
			stale := backup + ".stale-" + time.Now().UTC().Format("20060102T150405Z")
			if err := os.Rename(backup, stale); err != nil {
				return nil, fmt.Errorf("an old backup %s is in the way and could not be moved aside: %v", backup, err)
			}
		}
	}
	bf, err := os.OpenFile(backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, fi.Mode().Perm())
	switch {
	case err == nil:
		if _, werr := bf.Write(orig); werr != nil {
			bf.Close()
			return nil, werr
		}
		bf.Chmod(fi.Mode().Perm())
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			bf.Chown(int(st.Uid), int(st.Gid))
		}
		if err := bf.Close(); err != nil {
			return nil, err
		}
	case errors.Is(err, fs.ErrExist):
		// keep the first backup: it holds the true original
	default:
		return nil, err
	}

	tmp, err := os.CreateTemp(filepath.Dir(real), ".hopover-tmp-*")
	if err != nil {
		return nil, err
	}
	name := tmp.Name()
	cleanup := func() { tmp.Close(); os.Remove(name) }
	if _, err := tmp.Write(out); err != nil {
		cleanup()
		return nil, err
	}
	if err := tmp.Chmod(fi.Mode().Perm()); err != nil {
		cleanup()
		return nil, err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		tmp.Chown(int(st.Uid), int(st.Gid))
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return nil, err
	}
	if err := os.Rename(name, real); err != nil {
		os.Remove(name)
		return nil, err
	}
	af := &AppliedFile{Path: hostPath, Backup: backup, SHA256: sum(out)}
	for _, c := range changes {
		af.ChangeIDs = append(af.ChangeIDs, c.ID)
	}
	return af, nil
}

func jsonEq(raw json.RawMessage, v any) bool {
	var a any
	if json.Unmarshal(raw, &a) != nil {
		return false
	}
	return reflect.DeepEqual(a, normalize(v))
}

// normalize round-trips v through JSON so numbers and lists compare the same.
func normalize(v any) any {
	b, _ := json.Marshal(v)
	var out any
	json.Unmarshal(b, &out)
	return out
}

func applyNPM(api NPM, c Change) error {
	cur, err := api.Get(c.NPMKind, c.NPMID)
	if err != nil {
		return err
	}
	if !jsonEq(c.Before, cur[c.Field]) {
		return fmt.Errorf("%s: %s of %s changed since the plan was made; run the plan again", c.ID, c.Field, c.Name)
	}
	var after any
	json.Unmarshal(c.After, &after)
	if err := api.Patch(c.NPMKind, c.NPMID, map[string]any{c.Field: after}); err != nil {
		return err
	}
	chk, err := api.Get(c.NPMKind, c.NPMID)
	if err != nil {
		return err
	}
	if !jsonEq(c.After, chk[c.Field]) {
		return fmt.Errorf("%s: Nginx Proxy Manager did not keep the new %s; check it in the web UI", c.ID, c.Field)
	}
	return nil
}

// Undo restores the files from their backups and the Nginx Proxy Manager
// fields from their recorded "before" values. A file edited since Apply is
// left alone.
func Undo(root string, api NPM, appliedFile string) ([]string, []error) {
	rec, err := loadApplied(appliedFile)
	if err != nil {
		return nil, []error{err}
	}
	var done []string
	var errs []error
	isDone := map[string]bool{}
	for _, f := range rec.Files {
		real, err := resolveIn(root, f.Path)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		cur, err := os.ReadFile(real)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if sum(cur) != f.SHA256 {
			errs = append(errs, fmt.Errorf("%s was edited after Hopover changed it: not restoring (the original is in %s)", f.Path, f.Backup))
			continue
		}
		bak, err := os.ReadFile(f.Backup)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		fi, _ := os.Lstat(real)
		tmp, err := os.CreateTemp(filepath.Dir(real), ".hopover-tmp-*")
		if err != nil {
			errs = append(errs, err)
			continue
		}
		fail := func(err error) {
			tmp.Close()
			os.Remove(tmp.Name())
			errs = append(errs, fmt.Errorf("%s: %v (nothing was replaced)", f.Path, err))
		}
		if _, err := tmp.Write(bak); err != nil {
			fail(err)
			continue
		}
		if err := tmp.Chmod(fi.Mode().Perm()); err != nil {
			fail(err)
			continue
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			tmp.Chown(int(st.Uid), int(st.Gid))
		}
		if err := tmp.Sync(); err != nil {
			fail(err)
			continue
		}
		if err := tmp.Close(); err != nil {
			os.Remove(tmp.Name())
			errs = append(errs, fmt.Errorf("%s: %v (nothing was replaced)", f.Path, err))
			continue
		}
		if err := os.Rename(tmp.Name(), real); err != nil {
			os.Remove(tmp.Name())
			errs = append(errs, err)
			continue
		}
		os.Remove(f.Backup) // restored: a leftover backup would later be taken for the original of a newer file
		done = append(done, f.ChangeIDs...)
		isDone[f.Path] = true
	}
	for _, c := range rec.NPM {
		if api == nil {
			errs = append(errs, fmt.Errorf("%s: needs the Nginx Proxy Manager API to undo", c.ID))
			continue
		}
		cur, err := api.Get(c.NPMKind, c.NPMID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !jsonEq(c.After, cur[c.Field]) {
			errs = append(errs, fmt.Errorf("%s: %s of %s was changed again after Hopover: not restoring", c.ID, c.Field, c.Name))
			continue
		}
		var before any
		json.Unmarshal(c.Before, &before)
		if err := api.Patch(c.NPMKind, c.NPMID, map[string]any{c.Field: before}); err != nil {
			errs = append(errs, err)
			continue
		}
		done = append(done, c.ID)
		isDone[c.ID] = true
	}
	sort.Strings(done)
	// Forget what is back: it would be shown as applied, and a second undo would trip over it.
	left := Applied{SchemaVersion: rec.SchemaVersion}
	for _, f := range rec.Files {
		if !isDone[f.Path] {
			left.Files = append(left.Files, f)
		}
	}
	for _, c := range rec.NPM {
		if !isDone[c.ID] {
			left.NPM = append(left.NPM, c)
		}
	}
	if len(left.Files)+len(left.NPM) == 0 {
		os.Remove(appliedFile)
	} else if len(done) > 0 {
		if err := saveApplied(appliedFile, &left); err != nil {
			errs = append(errs, err)
		}
	}
	return done, errs
}

// ForgetOverwritten sets the record of applied changes aside when marker is newer. The marker is the
// one the migration script leaves after its final copy, which replaces the changed files with the old
// server's: after a rollback and a second cutover nothing in the record is still in place.
func ForgetOverwritten(appliedFile, marker string) {
	m, err1 := os.Lstat(marker)
	a, err2 := os.Lstat(appliedFile)
	if err1 == nil && err2 == nil && m.ModTime().After(a.ModTime()) {
		os.Rename(appliedFile, appliedFile+".overwritten-"+time.Now().UTC().Format("20060102T150405Z"))
	}
}

func loadApplied(f string) (*Applied, error) {
	b, err := os.ReadFile(f)
	if err != nil {
		return nil, err
	}
	var a Applied
	if err := json.Unmarshal(b, &a); err != nil {
		return nil, err
	}
	return &a, nil
}

func saveApplied(f string, a *Applied) error {
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	return writeFile0600(f, append(b, '\n'))
}

// within reports whether dir is root or below it. A root of "/" needs care:
// appending a separator to it would give "//" and match nothing.
func within(root, dir string) bool {
	if dir == root {
		return true
	}
	return strings.HasPrefix(dir, strings.TrimSuffix(root, string(filepath.Separator))+string(filepath.Separator))
}
