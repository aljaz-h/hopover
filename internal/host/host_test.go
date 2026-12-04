package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestAllowlistAccepts(t *testing.T) {
	id := strings.Repeat("a", 64)
	ok := []Cmd{
		{"docker", []string{"version", "--format", "{{.Server.Version}}"}},
		{"docker", []string{"compose", "version", "--short"}},
		{"docker", []string{"ps", "-a", "--no-trunc", "--format", "{{.ID}}"}},
		{"docker", []string{"inspect", "--type", "container", id, id[:12]}},
		{"docker", []string{"image", "inspect", "sha256:" + id}},
		{"docker", []string{"image", "inspect", "ghcr.io/example/app:1.2@sha256:" + id}},
		{"docker", []string{"image", "inspect", "localhost:5000/team/app:v1"}},
		{"docker", []string{"volume", "ls", "--format", "{{.Name}}"}},
		{"docker", []string{"volume", "inspect", "app_data-1.x"}},
		{"docker", []string{"network", "ls", "--no-trunc", "--format", "{{.ID}}"}},
		{"docker", []string{"network", "inspect", id}},
		{"ss", []string{"-H", "-ltunp"}},
		{"ip", []string{"-j", "addr", "show"}},
		{"df", []string{"-P", "-T", "-B1", "-x", "tmpfs", "-x", "devtmpfs", "-x", "squashfs", "-x", "overlay"}},
		{"du", []string{"-sx", "--block-size=1", "--", "/srv/app 1/data"}},
	}
	for _, c := range ok {
		if err := Validate(c); err != nil {
			t.Errorf("%v should be allowed: %v", c, err)
		}
	}
}

func TestAllowlistRejects(t *testing.T) {
	id := strings.Repeat("a", 64)
	bad := map[string]Cmd{
		"unknown program":               {"rm", []string{"-rf", "/"}},
		"git is never run":              {"git", []string{"status"}},
		"shell":                         {"sh", []string{"-c", "id"}},
		"absolute path as name":         {"/usr/bin/docker", []string{"ps"}},
		"docker run":                    {"docker", []string{"run", "alpine"}},
		"docker exec":                   {"docker", []string{"exec", id, "sh"}},
		"docker stop":                   {"docker", []string{"stop", id}},
		"docker rm":                     {"docker", []string{"rm", id}},
		"docker volume rm":              {"docker", []string{"volume", "rm", "x"}},
		"docker volume prune":           {"docker", []string{"volume", "prune", "-f"}},
		"docker cp":                     {"docker", []string{"cp", id + ":/etc/passwd", "/tmp"}},
		"docker ps other format":        {"docker", []string{"ps", "-a", "--no-trunc", "--format", "{{.Names}}"}},
		"docker ps extra flag":          {"docker", []string{"ps", "-a", "--no-trunc", "--format", "{{.ID}}", "--filter", "x"}},
		"docker inspect -f template":    {"docker", []string{"inspect", "--type", "container", "-f", "{{.Config.Env}}", id}},
		"docker inspect no ids":         {"docker", []string{"inspect", "--type", "container"}},
		"docker inspect option inj":     {"docker", []string{"inspect", "--type", "container", "--format={{json .}}"}},
		"docker inspect bad id":         {"docker", []string{"inspect", "--type", "container", "../../etc"}},
		"too many ids":                  {"docker", append([]string{"inspect", "--type", "container"}, make([]string, 101)...)},
		"image inspect option":          {"docker", []string{"image", "inspect", "-f", "x"}},
		"image ref leading dash":        {"docker", []string{"image", "inspect", "--help"}},
		"volume inspect traversal":      {"docker", []string{"volume", "inspect", "../x"}},
		"compose up":                    {"docker", []string{"compose", "up", "-d"}},
		"compose config prints secrets": {"docker", []string{"compose", "config"}},
		"ss other flags":                {"ss", []string{"-H", "-K"}},
		"ip addr add":                   {"ip", []string{"addr", "add", "1.2.3.4/32", "dev", "eth0"}},
		"ip link set":                   {"ip", []string{"link", "set", "eth0", "down"}},
		"du relative path":              {"du", []string{"-sx", "--block-size=1", "--", "relative"}},
		"du dotdot":                     {"du", []string{"-sx", "--block-size=1", "--", "/srv/../etc"}},
		"du newline":                    {"du", []string{"-sx", "--block-size=1", "--", "/srv\n/etc"}},
		"du two paths":                  {"du", []string{"-sx", "--block-size=1", "--", "/a", "/b"}},
		"du option instead of path":     {"du", []string{"-sx", "--block-size=1", "--", "--files0-from=/etc/passwd"}},
		"du no separator":               {"du", []string{"-sx", "--block-size=1", "/a"}},
		"df other flags":                {"df", []string{"-h"}},
	}
	for name, c := range bad {
		if err := Validate(c); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("%s: %v should be rejected, got %v", name, c, err)
		}
	}
}

func TestExecRunnerRefusesBeforeRunning(t *testing.T) {
	_, err := ExecRunner{}.Run(context.Background(), Cmd{"touch", []string{"/tmp/hopover-should-not-exist"}})
	if !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("err = %v", err)
	}
	if _, serr := os.Stat("/tmp/hopover-should-not-exist"); serr == nil {
		t.Fatal("command ran")
	}
	if _, err := (DeniedRunner{}).Run(context.Background(), Cmd{"df", nil}); !errors.Is(err, ErrNotLive) {
		t.Fatalf("DeniedRunner err = %v", err)
	}
}

func TestExecRunnerRunsAllowedCommandByAbsolutePath(t *testing.T) {
	if _, err := trustedBinary("df"); err != nil {
		t.Skip("no trusted df on this machine")
	}
	t.Setenv("HOPOVER_TEST_SECRET", "x")
	out, err := ExecRunner{}.Run(context.Background(), Cmd{"df", []string{"-P", "-T", "-B1", "-x", "tmpfs", "-x", "devtmpfs", "-x", "squashfs", "-x", "overlay"}})
	if err != nil && len(out) == 0 {
		t.Fatalf("df failed: %v", err)
	}
	for _, e := range cleanEnv {
		if strings.Contains(e, "HOPOVER") || strings.HasPrefix(e, "HOME=") && e != "HOME=/nonexistent" {
			t.Errorf("environment is not clean: %q", e)
		}
	}
}

func TestAllowedListsEverything(t *testing.T) {
	got := strings.Join(Allowed(), "\n")
	for _, want := range []string{"docker ps -a --no-trunc", "docker inspect --type container <container-id>...", "du -sx --block-size=1 -- <absolute-path>", "ss -H -ltunp"} {
		if !strings.Contains(got, want) {
			t.Errorf("Allowed() lacks %q:\n%s", want, got)
		}
	}
}

// ---- filesystem ---------------------------------------------------------------

func mk(t *testing.T) (root string, fsys *FS) {
	t.Helper()
	root = t.TempDir()
	f, err := NewFS(root)
	if err != nil {
		t.Fatal(err)
	}
	return f.Root(), f
}

func put(t *testing.T, p, content string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFSSymlinkEscape(t *testing.T) {
	root, f := mk(t)
	outside := t.TempDir()
	put(t, filepath.Join(outside, "secret.txt"), "top secret")
	put(t, filepath.Join(root, "etc/inside.txt"), "ok")
	os.Symlink(outside, filepath.Join(root, "link-dir"))
	os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "link-file"))
	os.Symlink("inside.txt", filepath.Join(root, "etc/rel-link"))
	os.Symlink("../../../../../../../../etc/passwd", filepath.Join(root, "etc/dotdot"))

	if _, err := f.ReadFile("/link-file", 100); !errors.Is(err, ErrEscape) {
		t.Errorf("file symlink out of root: %v", err)
	}
	if _, err := f.ReadFile("/link-dir/secret.txt", 100); !errors.Is(err, ErrEscape) {
		t.Errorf("dir symlink out of root: %v", err)
	}
	if _, err := f.Stat("/link-dir"); !errors.Is(err, ErrEscape) {
		t.Errorf("Stat through symlink: %v", err)
	}
	if _, err := f.ReadFile("/etc/dotdot", 100); !errors.Is(err, ErrEscape) {
		t.Errorf("../ symlink: %v", err)
	}
	if _, err := f.ReadDir("/link-dir", 10); !errors.Is(err, ErrEscape) {
		t.Errorf("ReadDir through symlink: %v", err)
	}
	if b, err := f.ReadFile("/etc/rel-link", 100); err != nil || string(b) != "ok" {
		t.Errorf("symlink that stays inside the root must work: %q %v", b, err)
	}
	if _, err := f.ReadFile("/etc/../../../outside", 100); err == nil {
		t.Error("path traversal with .. must not leave the root")
	}
	// Lstat on the link itself is fine and reports a symlink.
	if fi, err := f.Lstat("/link-file"); err != nil || !fi.IsSymlink() {
		t.Errorf("Lstat of link: %+v %v", fi, err)
	}
}

func TestFSWalkNeverFollowsSymlinks(t *testing.T) {
	root, f := mk(t)
	outside := t.TempDir()
	put(t, filepath.Join(outside, "deep/compose.yaml"), "x")
	os.Symlink(outside, filepath.Join(root, "srv-link"))
	put(t, filepath.Join(root, "srv/a/b/c/d.txt"), "x")
	var seen []string
	res, err := f.Walk("/", WalkOpts{MaxDepth: 10, MaxEntries: 1000}, func(i FileInfo, d int) Action {
		seen = append(seen, i.Path)
		return Continue
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range seen {
		if strings.Contains(p, "deep") || strings.Contains(p, "compose.yaml") {
			t.Errorf("walked through a symlink: %s", p)
		}
	}
	if res.Symlinks != 1 {
		t.Errorf("symlinks counted = %d", res.Symlinks)
	}
	if _, err := f.Walk("/srv-link", WalkOpts{MaxDepth: 3}, func(FileInfo, int) Action { return Continue }); !errors.Is(err, ErrEscape) {
		t.Errorf("walking a root that is a symlink out: %v", err)
	}
}

func TestFSWalkLimits(t *testing.T) {
	root, f := mk(t)
	put(t, filepath.Join(root, "a/b/c/d/e.txt"), "x")
	for i := 0; i < 20; i++ {
		put(t, filepath.Join(root, "many", string(rune('a'+i))+".txt"), "x")
	}
	var deepest int
	f.Walk("/a", WalkOpts{MaxDepth: 2}, func(i FileInfo, d int) Action { deepest = max(deepest, d); return Continue })
	if deepest != 2 {
		t.Errorf("depth limit: deepest = %d", deepest)
	}
	res, _ := f.Walk("/many", WalkOpts{MaxDepth: 1, MaxEntries: 5}, func(FileInfo, int) Action { return Continue })
	if !res.Truncated || res.Entries != 5 {
		t.Errorf("entry limit: %+v", res)
	}
	n := 0
	f.Walk("/", WalkOpts{MaxDepth: 9}, func(i FileInfo, d int) Action {
		n++
		if i.Name == "a" {
			return SkipDir
		}
		return Continue
	})
	if n > 3+20 {
		t.Errorf("SkipDir not honoured: %d entries", n)
	}
}

func TestFSReadLimitsAndSpecialFiles(t *testing.T) {
	root, f := mk(t)
	put(t, filepath.Join(root, "big"), strings.Repeat("x", 1000))
	if _, err := f.ReadFile("/big", 999); !errors.Is(err, ErrTooLarge) {
		t.Errorf("size limit: %v", err)
	}
	if b, err := f.ReadFile("/big", 1000); err != nil || len(b) != 1000 {
		t.Errorf("exact limit: %d %v", len(b), err)
	}
	if b, err := f.ReadHead("/big", 16); err != nil || len(b) != 16 {
		t.Errorf("ReadHead: %d %v", len(b), err)
	}
	if b, err := f.ReadHead("/big", 5000); err != nil || len(b) != 1000 {
		t.Errorf("ReadHead on short file: %d %v", len(b), err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "fifo"), 0o644); err != nil {
		t.Skip("no mkfifo")
	}
	if _, err := f.ReadFile("/fifo", 10); !errors.Is(err, ErrNotRegular) { // must return, not hang
		t.Errorf("fifo: %v", err)
	}
	if _, err := f.ReadFile("relative", 10); !errors.Is(err, ErrRelative) {
		t.Errorf("relative path: %v", err)
	}
	if _, err := f.ReadFile("/etc", 10); err == nil {
		t.Error("directory read must fail")
	}
}

func TestFSRootRules(t *testing.T) {
	if _, err := NewFS("relative/dir"); !errors.Is(err, ErrRelative) {
		t.Errorf("relative root: %v", err)
	}
	if _, err := NewFS("/does/not/exist"); err == nil {
		t.Error("missing root accepted")
	}
	_, f := mk(t)
	if f.Live() {
		t.Error("a temp dir is not live")
	}
	if live, _ := NewFS("/"); !live.Live() {
		t.Error("/ must be live")
	}
}
