package inventory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/host"
)

func sqlite(wal bool, pageSize int) []byte {
	b := make([]byte, 4096)
	copy(b, "SQLite format 3\x00")
	b[16], b[17] = byte(pageSize>>8), byte(pageSize)
	if wal {
		b[18] = 2
	} else {
		b[18] = 1
	}
	return b
}

func put(t *testing.T, root, p string, b []byte, mode os.FileMode) {
	t.Helper()
	full := filepath.Join(root, p)
	os.MkdirAll(filepath.Dir(full), 0o755)
	if err := os.WriteFile(full, b, mode); err != nil {
		t.Fatal(err)
	}
}

func newEnv(t *testing.T) (*collect.Env, string) {
	t.Helper()
	fsys, err := host.NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	o := collect.DefaultOptions()
	return collect.New(fsys, host.DeniedRunner{}, o, nil), fsys.Root()
}

func TestSQLiteDetectedByHeaderNotByName(t *testing.T) {
	env, root := newEnv(t)
	put(t, root, "srv/a/data.bin", sqlite(true, 4096), 0o644)                // odd name, real database
	put(t, root, "srv/a/other.db", []byte(strings.Repeat("x", 4096)), 0o644) // right name, not a database
	put(t, root, "srv/a/v4.db", append([]byte("SQLite format 4\x00"), make([]byte, 4080)...), 0o644)
	put(t, root, "srv/a/big.sqlite", sqlite(false, 1), 0o644)        // page size 1 means 65536
	put(t, root, "srv/a/short.db", sqlite(false, 4096)[:300], 0o644) // truncated: size is not a multiple of 512
	put(t, root, "srv/a/photo.jpg", sqlite(false, 4096), 0o644)      // media extension is skipped
	f := New()
	f.Walk(env, "/srv", host.WalkOpts{MaxDepth: 5, MaxEntries: 1000})
	if len(f.SQLite) != 2 {
		t.Fatalf("found %v", SortedKeys(f.SQLite))
	}
	if h := f.SQLite["/srv/a/data.bin"]; !h.WAL || h.PageSize != 4096 || h.Size != 4096 {
		t.Errorf("data.bin = %+v", h)
	}
	if h := f.SQLite["/srv/a/big.sqlite"]; h.WAL || h.PageSize != 65536 {
		t.Errorf("big.sqlite = %+v", h)
	}
}

func TestWalkSkipsSymlinksNoiseDirsAndRespectsLimits(t *testing.T) {
	env, root := newEnv(t)
	outside := t.TempDir()
	put(t, outside, "compose.yaml", []byte("services: {}"), 0o644)
	os.MkdirAll(filepath.Join(root, "srv"), 0o755)
	os.Symlink(outside, filepath.Join(root, "srv/out"))
	put(t, root, "srv/app/compose.yaml", []byte("services: {}"), 0o644)
	put(t, root, "srv/app/node_modules/x/compose.yaml", []byte("services: {}"), 0o644)
	put(t, root, "srv/app/.git/compose.yaml", []byte("services: {}"), 0o644)
	put(t, root, "srv/a/b/c/d/e/f/g/h/compose.yaml", []byte("services: {}"), 0o644)
	put(t, root, "srv/app/huge.sh", []byte("#!/bin/sh\n"+strings.Repeat("# x\n", 100000)), 0o755)
	put(t, root, "srv/app/ok.sh", []byte("#!/bin/sh\nls\n"), 0o755)
	put(t, root, "srv/app/tool", []byte("#!/bin/sh\nls\n"), 0o755) // no extension, shebang
	put(t, root, "srv/app/binary", []byte("\x7fELF....."), 0o755)  // no extension, not a script
	f := New()
	f.Walk(env, "/srv", host.WalkOpts{MaxDepth: 4, MaxEntries: 1000})
	if got := SortedKeys(f.Compose); len(got) != 1 || got[0] != "/srv/app/compose.yaml" {
		t.Errorf("compose files = %v (symlink target, node_modules, .git and too-deep files must be skipped)", got)
	}
	if got := SortedKeys(f.Scripts); strings.Join(got, ",") != "/srv/app/ok.sh,/srv/app/tool" {
		t.Errorf("scripts = %v (oversized and non-script files must be skipped)", got)
	}
}

func TestEntryLimitMarksScanPartial(t *testing.T) {
	env, root := newEnv(t)
	for i := 0; i < 30; i++ {
		put(t, root, filepath.Join("srv", strings.Repeat("a", i+1)), []byte("x"), 0o644)
	}
	f := New()
	f.Walk(env, "/srv", host.WalkOpts{MaxDepth: 2, MaxEntries: 10})
	found := false
	for _, p := range env.Partials() {
		found = found || p.Section == "inventory" && strings.Contains(p.Reason, "stopped after 10")
	}
	if !found {
		t.Errorf("partials = %+v", env.Partials())
	}
}

func TestArchiveFoldersAndRepos(t *testing.T) {
	env, root := newEnv(t)
	for _, n := range []string{"db-2026-11-28.sql.gz", "db-2026-11-29.sql.gz", "db-2026-11-30.sql.gz", "notes.txt"} {
		put(t, root, "srv/backups/"+n, []byte("x"), 0o644)
	}
	for _, n := range []string{"passwd.bak", "dpkg.status.0", "group.bak", "mysite.tar.gz"} {
		put(t, root, "var/backups/"+n, []byte("x"), 0o644)
	}
	for _, p := range []string{"config", "keys/k", "snapshots/s", "data/00/x", "index/i"} {
		put(t, root, "srv/restic/"+p, []byte("x"), 0o644)
	}
	put(t, root, "srv/borg/README", []byte("This is a Borg Backup repository.\n"), 0o644)
	put(t, root, "srv/borg/config", []byte("x"), 0o644)
	put(t, root, "srv/borg/hints.1", []byte("x"), 0o644)
	put(t, root, "srv/borg/data/0/1", []byte("x"), 0o644)
	put(t, root, "srv/notborg/README", []byte("hello"), 0o644)
	put(t, root, "srv/notborg/config", []byte("x"), 0o644)
	put(t, root, "srv/notborg/hints.1", []byte("x"), 0o644)
	put(t, root, "srv/notborg/data/0/1", []byte("x"), 0o644)
	f := New()
	f.Walk(env, "/srv", host.WalkOpts{MaxDepth: 5, MaxEntries: 1000})
	f.Walk(env, "/var/backups", host.WalkOpts{MaxDepth: 5, MaxEntries: 1000})
	a := f.Archives["/srv/backups"]
	if a == nil || a.Files != 3 || a.Dated != 3 {
		t.Errorf("srv/backups = %+v", a)
	}
	if v := f.Archives["/var/backups"]; v == nil || v.Files != 1 {
		t.Errorf("only mysite.tar.gz may count in /var/backups (stock dpkg/passwd/group files ignored): %+v", v)
	}
	if f.Repos["/srv/restic"] != "restic" || f.Repos["/srv/borg"] != "borg" || len(f.Repos) != 2 {
		t.Errorf("repos = %v", f.Repos)
	}
}
