package compose

import (
	"bufio"
	"bytes"
	"path"
	"regexp"
	"strings"

	"github.com/aljaz-h/hopover/internal/collect"
)

var reCommit = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// GitHead reads the checked-out branch and commit of the git repository that
// contains dir, straight from the .git files (git itself is never run).
// ok means a repository was found; commit is empty if it could not be read.
// It walks up at most six levels and ignores worktree/submodule .git files.
func GitHead(env *collect.Env, dir string) (branch, commit string, ok bool) {
	d := path.Clean(dir)
	for i := 0; i < 7; i++ {
		gd := path.Join(d, ".git")
		if fi, err := env.FS.Lstat(gd); err == nil && fi.IsDir() {
			return readHead(env, gd)
		}
		if d == "/" {
			break
		}
		d = path.Dir(d)
	}
	return "", "", false
}

func readHead(env *collect.Env, gitDir string) (string, string, bool) {
	b, err := env.FS.ReadFile(path.Join(gitDir, "HEAD"), 4096)
	if err != nil {
		return "", "", false
	}
	head := strings.TrimSpace(string(b))
	ref, isRef := strings.CutPrefix(head, "ref: ")
	if !isRef {
		if reCommit.MatchString(head) {
			return "(detached)", head, true
		}
		return "", "", false
	}
	branch := strings.TrimPrefix(ref, "refs/heads/")
	if rb, err := env.FS.ReadFile(path.Join(gitDir, ref), 4096); err == nil {
		if c := strings.TrimSpace(string(rb)); reCommit.MatchString(c) {
			return branch, c, true
		}
	}
	if pb, err := env.FS.ReadFile(path.Join(gitDir, "packed-refs"), 4<<20); err == nil {
		sc := bufio.NewScanner(bytes.NewReader(pb))
		for sc.Scan() {
			if c, name, ok := strings.Cut(sc.Text(), " "); ok && name == ref && reCommit.MatchString(c) {
				return branch, c, true
			}
		}
	}
	return branch, "", true // a repository whose current commit could not be read
}
