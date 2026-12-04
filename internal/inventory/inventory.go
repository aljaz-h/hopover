// Package inventory walks the search roots once and records the files that
// the collectors care about: compose files, scripts, SQLite databases (found
// by file header), dump/archive folders and restic/borg repositories.
package inventory

import (
	"bytes"
	"encoding/binary"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/host"
)

type SQLiteHead struct {
	Path     string
	Size     int64
	PageSize int
	WAL      bool
}

type ArchiveDir struct {
	Dir    string
	Files  int
	Bytes  int64
	Newest time.Time
	Dated  int
	Exts   map[string]int
}

type Found struct {
	Compose  map[string]host.FileInfo
	Scripts  map[string]host.FileInfo
	SQLite   map[string]SQLiteHead
	Archives map[string]*ArchiveDir
	Repos    map[string]string // dir -> restic | borg
	Walked   []string
}

func New() *Found {
	return &Found{Compose: map[string]host.FileInfo{}, Scripts: map[string]host.FileInfo{},
		SQLite: map[string]SQLiteHead{}, Archives: map[string]*ArchiveDir{}, Repos: map[string]string{}}
}

var skipDirs = map[string]bool{
	"node_modules": true, ".git": true, ".cache": true, ".npm": true, ".cargo": true, ".rustup": true,
	".gradle": true, ".m2": true, "__pycache__": true, ".venv": true, "venv": true, "site-packages": true,
	".mozilla": true, ".pki": true, ".nvm": true, ".rbenv": true, ".pyenv": true, ".asdf": true, ".sdkman": true, ".vscode-server": true, ".thunderbird": true, "snap": true, ".local": true,
}

var (
	reComposeName = regexp.MustCompile(`^(docker-)?compose(\.[A-Za-z0-9_-]+)?\.ya?ml$`)
	reArchive     = regexp.MustCompile(`(?i)\.(sql|sql\.gz|sql\.zst|sql\.bz2|sql\.xz|dump|dump\.gz|pgdump|tar|tar\.gz|tgz|tar\.zst|tar\.xz|tar\.bz2|tbz2|zip|7z|bak|bkp|rdb)$`)
	reDated       = regexp.MustCompile(`(?:19|20)\d{2}[-_]?(?:0[1-9]|1[0-2])[-_]?(?:0[1-9]|[12]\d|3[01])`)
	reStockBackup = regexp.MustCompile(`^(dpkg|apt|passwd|group|shadow|gshadow|alternatives|subuid|subgid)`)
	reNotSQLite   = regexp.MustCompile(`(?i)\.(jpe?g|png|gif|webp|mp[34]|mkv|avi|mov|iso|zip|gz|xz|zst|bz2|tar|tgz|pdf|woff2?|ttf|so|class|jar|wasm|img|log|js|css|html|svg|json|txt|md|py|go|rs|c|h|o|a|sh)$`)
	reScriptExt   = regexp.MustCompile(`(?i)\.(sh|bash|zsh)$`)
)

var sqliteMagic = []byte("SQLite format 3\x00")

// Walk adds everything found under root to f.
func (f *Found) Walk(env *collect.Env, root string, o host.WalkOpts) {
	if _, err := env.FS.Lstat(root); err != nil {
		env.FileErr("inventory", root, err)
		return
	}
	f.Walked = append(f.Walked, root)
	markers := map[string]map[string]bool{} // dir -> interesting child names (suffix "/" = dir)
	mark := func(dir, name string, isDir bool) {
		m := markers[dir]
		if m == nil {
			m = map[string]bool{}
			markers[dir] = m
		}
		if isDir {
			name += "/"
		}
		m[name] = true
	}

	res, err := env.FS.Walk(root, o, func(i host.FileInfo, depth int) host.Action {
		if i.IsSymlink() {
			return host.Continue // never followed
		}
		dir := path.Dir(i.Path)
		if i.IsDir() {
			if skipDirs[i.Name] && i.Path != root {
				return host.SkipDir
			}
			switch i.Name {
			case "keys", "snapshots", "data", "locks", "index":
				mark(dir, i.Name, true)
			}
			return host.Continue
		}
		if !i.IsRegular() {
			return host.Continue
		}
		switch {
		case reComposeName.MatchString(i.Name):
			f.Compose[i.Path] = i
		}
		switch i.Name {
		case "config", "README":
			mark(dir, i.Name, false)
		}
		if strings.HasPrefix(i.Name, "hints.") || strings.HasPrefix(i.Name, "index.") {
			mark(dir, "idx", false)
		}
		if i.Size > 2 && i.Size <= env.Opts.MaxFileBytes {
			if reScriptExt.MatchString(i.Name) {
				f.Scripts[i.Path] = i
			} else if i.Mode&0o111 != 0 && !strings.Contains(i.Name, ".") {
				if h, err := env.FS.ReadHead(i.Path, 2); err == nil && string(h) == "#!" {
					f.Scripts[i.Path] = i
				}
			}
		}
		if i.Size >= 512 && i.Size%512 == 0 && !reNotSQLite.MatchString(i.Name) {
			if h, err := env.FS.ReadHead(i.Path, 100); err == nil && len(h) >= 20 && bytes.Equal(h[:16], sqliteMagic) {
				ps := int(binary.BigEndian.Uint16(h[16:18]))
				if ps == 1 {
					ps = 65536
				}
				f.SQLite[i.Path] = SQLiteHead{Path: i.Path, Size: i.Size, PageSize: ps, WAL: h[18] == 2}
			}
		}
		if reArchive.MatchString(i.Name) && !(strings.HasPrefix(dir, "/var/backups") && reStockBackup.MatchString(i.Name)) {
			a := f.Archives[dir]
			if a == nil {
				a = &ArchiveDir{Dir: dir, Exts: map[string]int{}}
				f.Archives[dir] = a
			}
			a.Files++
			a.Bytes += i.Size
			if i.ModTime.After(a.Newest) {
				a.Newest = i.ModTime
			}
			if reDated.MatchString(i.Name) {
				a.Dated++
			}
			a.Exts[strings.ToLower(path.Ext(i.Name))]++
		}
		return host.Continue
	})
	if err != nil {
		env.FileErr("inventory", root, err)
		return
	}
	for _, we := range res.Errors {
		env.FileErr("inventory", we.Path, we.Err)
	}
	if res.Truncated {
		env.AddPartial("inventory", "walk of "+root+" stopped after "+strconv.Itoa(res.Entries)+" entries (limit); results for it are incomplete")
	}
	for _, m := range res.OtherMounts {
		env.Info("inventory", m, "another filesystem is mounted here and was not scanned; add it with --compose-dir if it holds apps")
	}
	// restic / borg repositories by on-disk structure.
	for dir, m := range markers {
		switch {
		case m["config"] && m["keys/"] && m["snapshots/"] && m["data/"]:
			f.Repos[dir] = "restic"
		case m["README"] && m["config"] && m["data/"] && m["idx"]:
			if b, err := env.FS.ReadFile(path.Join(dir, "README"), 4096); err == nil && bytes.Contains(b, []byte("Borg Backup repository")) {
				f.Repos[dir] = "borg"
			}
		}
	}
}

// SortedKeys returns the keys of a string-keyed map in order.
func SortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
