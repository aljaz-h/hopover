package collect

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aljaz-h/hopover/internal/host"
)

type rec struct {
	calls []host.Cmd
	out   string
	err   error
}

func (r *rec) Run(_ context.Context, c host.Cmd) ([]byte, error) {
	r.calls = append(r.calls, c)
	return []byte(r.out), r.err
}

func newEnv(t *testing.T, live bool, r host.Runner, o Options) (*Env, string) {
	t.Helper()
	f, err := host.NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := New(f, r, o, nil)
	if live {
		e.Live, e.Run = true, r
	}
	return e, f.Root()
}

func TestNonLiveEnvNeverUsesRunner(t *testing.T) {
	r := &rec{out: "1\tx"}
	e, root := newEnv(t, false, r, DefaultOptions())
	os.MkdirAll(filepath.Join(root, "srv"), 0o755)
	if _, err := e.Exec(context.Background(), "docker", "ps", "-a", "--no-trunc", "--format", "{{.ID}}"); !errors.Is(err, host.ErrNotLive) {
		t.Errorf("Exec err = %v", err)
	}
	if _, ok := e.Size(context.Background(), "/srv"); ok {
		t.Error("size measured on a non-live root")
	}
	if len(r.calls) != 0 {
		t.Fatalf("runner used: %v", r.calls)
	}
	found := false
	for _, p := range e.Partials() {
		found = found || p.Section == "sizes"
	}
	if !found {
		t.Error("sizes not marked partial")
	}
}

func TestSizeUsesDuOnceAndSkipsVirtualPaths(t *testing.T) {
	r := &rec{out: "4096\t/srv/app\n"}
	e, root := newEnv(t, true, r, DefaultOptions())
	os.MkdirAll(filepath.Join(root, "srv/app"), 0o755)
	os.WriteFile(filepath.Join(root, "srv/file"), []byte("12345"), 0o644)
	for i := 0; i < 3; i++ {
		if n, ok := e.Size(context.Background(), "/srv/app"); !ok || n != 4096 {
			t.Fatalf("size = %d %v", n, ok)
		}
	}
	if len(r.calls) != 1 || r.calls[0].Name != "du" || strings.Join(r.calls[0].Args, " ") != "-sx --block-size=1 -- /srv/app" {
		t.Errorf("calls = %v (du must be called once per path, with validated args)", r.calls)
	}
	if err := host.Validate(r.calls[0]); err != nil {
		t.Error(err)
	}
	if n, ok := e.Size(context.Background(), "/srv/file"); !ok || n != 5 {
		t.Errorf("file size = %d %v (files need no du)", n, ok)
	}
	for _, p := range []string{"/", "/proc/1", "/run/docker.sock", "/var/run", "/dev/null"} {
		if _, ok := e.Size(context.Background(), p); ok {
			t.Errorf("size measured for %s", p)
		}
	}
	if len(r.calls) != 1 {
		t.Errorf("extra commands: %v", r.calls)
	}
}

func TestNoSizesFlag(t *testing.T) {
	r := &rec{}
	o := DefaultOptions()
	o.NoSizes = true
	e, root := newEnv(t, true, r, o)
	os.MkdirAll(filepath.Join(root, "srv"), 0o755)
	if _, ok := e.Size(context.Background(), "/srv"); ok || len(r.calls) != 0 {
		t.Error("--no-sizes ignored")
	}
}

func TestOwnersSummarizeNumericIDs(t *testing.T) {
	e, root := newEnv(t, false, host.DeniedRunner{}, DefaultOptions())
	os.MkdirAll(filepath.Join(root, "d/sub"), 0o755)
	for _, n := range []string{"d/a", "d/b", "d/sub/c"} {
		os.WriteFile(filepath.Join(root, n), []byte("x"), 0o644)
	}
	o, sampled := e.Owners("/d")
	if sampled || len(o) == 0 {
		t.Fatalf("owners = %+v sampled=%v", o, sampled)
	}
	total := 0
	for _, x := range o {
		total += x.Count
	}
	if total != 5 { // the directory itself, sub, and three files
		t.Errorf("count = %d", total)
	}
	// deep trees and big trees are sampled, and say so
	for i := 0; i < 6; i++ {
		os.MkdirAll(filepath.Join(root, "deep/a/b/c/d/e/f"), 0o755)
	}
	if _, s := e.Owners("/deep"); !s {
		t.Error("depth-limited sample not flagged")
	}
	if _, s := e.Owners("/missing"); s {
		t.Error("missing path")
	}
}

func TestFileErrClassification(t *testing.T) {
	e, _ := newEnv(t, false, host.DeniedRunner{}, DefaultOptions())
	e.FileErr("compose", "/a", fs.ErrNotExist)
	e.FileErr("compose", "/b", fs.ErrPermission)
	e.FileErr("compose", "/c", fs.ErrPermission)
	e.FileErr("scripts", "/d", host.ErrTooLarge)
	e.FileErr("x", "/e", host.ErrEscape)
	p := e.Partials()
	if len(p) != 1 || p[0].Section != "compose" || !strings.Contains(p[0].Reason, "2 path(s)") || !strings.Contains(p[0].Reason, "run as root") {
		t.Errorf("partials = %+v (a missing file is normal, permission errors make a section partial)", p)
	}
	if len(e.Attn) != 2 {
		t.Errorf("attention = %+v", e.Attn)
	}
}

func TestAttentionIsScrubbedAndDeduplicated(t *testing.T) {
	e, _ := newEnv(t, false, host.DeniedRunner{}, DefaultOptions())
	e.Warn("a", "item", "failed with PGPASSWORD=hunter2secret and postgres://u:pw99999@h/db")
	e.Warn("a", "item", "failed with PGPASSWORD=hunter2secret and postgres://u:pw99999@h/db")
	e.AddPartial("docker", "error: --password=hunter2secret")
	if len(e.Attn) != 1 || strings.Contains(e.Attn[0].Message, "hunter2secret") || strings.Contains(e.Attn[0].Message, "pw99999") {
		t.Errorf("attention = %+v", e.Attn)
	}
	if p := e.Partials(); len(p) != 1 || strings.Contains(p[0].Reason, "hunter2secret") {
		t.Errorf("partials = %+v", p)
	}
}
