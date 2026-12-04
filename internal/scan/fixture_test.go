package scan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/host"
)

var fixedNow = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

// canaries are fake secrets planted in the fixtures. None may ever reach
// the report, the summary or the logs.
var canaries = []string{
	"canarysecret123", "CanaryEnvSecret", "CanaryTokenXYZ", "CanaryPw", "CanaryComposeSecret", "CanaryComposePg",
	"CanaryDotEnvSecret", "CanaryApiKeyValue", "CanaryLabelSecret", "CanaryUnitToken", "CanaryRclonePass",
	"CanaryEtcDefaultSecret", "CanaryRedisPass", "CanaryImageEnv",
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			l, _ := os.Readlink(p)
			return os.Symlink(l, target)
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		default:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			return os.WriteFile(target, b, info.Mode().Perm())
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}

func sqliteBytes(wal bool) []byte {
	b := make([]byte, 4096)
	copy(b, "SQLite format 3\x00")
	b[16], b[17] = 0x10, 0x00 // page size 4096
	if wal {
		b[18], b[19] = 2, 2
	} else {
		b[18], b[19] = 1, 1
	}
	return b
}

// newFixture builds a disposable copy of testdata/server1 plus the files
// that git cannot store (nested .git) or that must be binary (SQLite).
func newFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	copyTree(t, "../../testdata/server1", root)
	write := func(p string, b []byte) {
		t.Helper()
		full := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("srv/app1/data/app.db", sqliteBytes(true))
	write("srv/app1/data/app.db-wal", []byte("wal data"))
	write("srv/app1/data/app.db-shm", make([]byte, 32))
	write("srv/app1/data/fake.db", append([]byte("SQLite format 4\x00"), make([]byte, 4080)...))
	write("srv/app1/data/notes.db", []byte(strings.Repeat("hello world ", 342)[:4096]))
	write("srv/npm/data/database.sqlite", sqliteBytes(false))
	write("srv/misc/host-app.sqlite3", sqliteBytes(false))
	write("srv/app1/worker/.git/HEAD", []byte("ref: refs/heads/main\n"))
	write("srv/app1/worker/.git/refs/heads/main", []byte("0123456789abcdef0123456789abcdef01234567\n"))
	for _, d := range []string{"2026-11-28", "2026-11-29", "2026-11-30"} {
		ts := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)
		os.Chtimes(filepath.Join(root, "srv/backups/db-"+d+".sql.gz"), ts, ts)
	}
	ts := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for _, f := range []string{"a.tar.gz", "b.tar.gz"} {
		os.Chtimes(filepath.Join(root, "srv/misc", f), ts, ts)
	}
	return root
}

// fakeRunner answers allowlisted commands from canned data and fails the
// test for anything that is not on the allowlist.
type fakeRunner struct {
	t     *testing.T
	mu    sync.Mutex
	calls []string
}

func (f *fakeRunner) Run(ctx context.Context, c host.Cmd) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, c.String())
	f.mu.Unlock()
	if err := host.Validate(c); err != nil {
		f.t.Errorf("scan ran a command that is not on the allowlist: %s", c)
		return nil, err
	}
	td := func(n string) []byte {
		b, err := os.ReadFile("../../testdata/" + n)
		if err != nil {
			f.t.Fatal(err)
		}
		return b
	}
	ids := func(file string, key string) []byte {
		var raw []map[string]any
		json.Unmarshal(td(file), &raw)
		var sb strings.Builder
		for _, r := range raw {
			fmt.Fprintln(&sb, r[key])
		}
		return []byte(sb.String())
	}
	a := c.Args
	switch c.Name {
	case "docker":
		switch {
		case a[0] == "version":
			return []byte("27.3.1\n"), nil
		case a[0] == "compose":
			return []byte("2.29.1\n"), nil
		case a[0] == "ps":
			return ids("docker/containers.json", "Id"), nil
		case a[0] == "inspect":
			return td("docker/containers.json"), nil
		case a[0] == "image":
			switch {
			case strings.HasPrefix(a[2], "sha256:"):
				return td("docker/images.json"), nil
			case a[2] == "redis:7":
				return td("docker/image-redis7.json"), nil
			}
			return []byte("[]"), &host.CmdError{Name: "docker", ExitCode: 1, Msg: "No such image"}
		case a[0] == "volume" && a[1] == "ls":
			return ids("docker/volumes.json", "Name"), nil
		case a[0] == "volume":
			return td("docker/volumes.json"), nil
		case a[0] == "network" && a[1] == "ls":
			return ids("docker/networks.json", "Id"), nil
		case a[0] == "network":
			return td("docker/networks.json"), nil
		}
	case "ip":
		return td("cmd/ip-addr.json"), nil
	case "ss":
		return td("cmd/ss.txt"), nil
	case "df":
		return td("cmd/df.txt"), nil
	case "du":
		return []byte("1048576\t" + a[len(a)-1] + "\n"), nil
	}
	return nil, errors.New("fakeRunner: unhandled " + c.String())
}

func liveOpts(t *testing.T, root string, fr *fakeRunner) Options {
	co := collect.DefaultOptions()
	return Options{
		Root: root, Collect: co, Runner: fr, Version: "test", Now: func() time.Time { return fixedNow },
		testEnv: func(e *collect.Env) { e.Live, e.EUID, e.Run = true, 0, fr },
	}
}
