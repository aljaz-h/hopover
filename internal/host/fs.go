// Package host is Hopover's only door to the machine being scanned.
//
// It offers read-only filesystem access confined to a root directory, and a
// command runner that only executes allowlisted commands with validated
// arguments. Nothing in this package can write, delete or change anything.
package host

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

var (
	ErrEscape     = errors.New("path resolves outside the scan root (symlink not followed)")
	ErrNotRegular = errors.New("not a regular file")
	ErrTooLarge   = errors.New("file exceeds the size limit")
	ErrRelative   = errors.New("path must be absolute")
)

// FileInfo describes one filesystem entry. Path is the host-view path (the
// scan root prefix is never included).
type FileInfo struct {
	Path    string
	Name    string
	Size    int64
	Mode    fs.FileMode
	UID     uint32
	GID     uint32
	ModTime time.Time
	Dev     uint64
}

func (f FileInfo) IsDir() bool     { return f.Mode.IsDir() }
func (f FileInfo) IsRegular() bool { return f.Mode.IsRegular() }
func (f FileInfo) IsSymlink() bool { return f.Mode&fs.ModeSymlink != 0 }

func toInfo(hostPath string, fi fs.FileInfo) FileInfo {
	out := FileInfo{Path: hostPath, Name: fi.Name(), Size: fi.Size(), Mode: fi.Mode(), ModTime: fi.ModTime()}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		out.UID, out.GID, out.Dev = st.Uid, st.Gid, uint64(st.Dev)
	}
	return out
}

// FS is a read-only view of a directory tree. With root "/" it is the live
// system; otherwise it is a mounted copy, and paths are reported as if the
// root were "/".
type FS struct{ root string }

// NewFS returns a view rooted at root, which must be an existing directory.
func NewFS(root string) (*FS, error) {
	if !filepath.IsAbs(root) {
		return nil, fmt.Errorf("root %q: %w", root, ErrRelative)
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(root))
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(real)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("root %q is not a directory", root)
	}
	return &FS{root: real}, nil
}

func (f *FS) Root() string { return f.root }

// Live reports whether this view is the running system's real root.
func (f *FS) Live() bool { return f.root == "/" }

func (f *FS) join(p string) (string, error) {
	if !path.IsAbs(p) {
		return "", fmt.Errorf("%q: %w", p, ErrRelative)
	}
	p = path.Clean(p)
	if f.Live() {
		return p, nil
	}
	return f.root + p, nil
}

func (f *FS) within(real string) bool {
	return f.Live() || real == f.root || strings.HasPrefix(real, f.root+"/")
}

// resolve maps a host path to a real path, following symlinks only while
// they stay inside the root.
func (f *FS) resolve(p string) (string, error) {
	j, err := f.join(p)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(j)
	if err != nil {
		return "", err
	}
	if !f.within(real) {
		return "", ErrEscape
	}
	return real, nil
}

// Lstat describes p without following a symlink in the final component.
func (f *FS) Lstat(p string) (FileInfo, error) {
	p = path.Clean(p)
	var real string
	if p == "/" {
		r, err := f.resolve("/")
		if err != nil {
			return FileInfo{}, err
		}
		real = r
	} else {
		parent, err := f.resolve(path.Dir(p))
		if err != nil {
			return FileInfo{}, err
		}
		real = filepath.Join(parent, path.Base(p))
	}
	fi, err := os.Lstat(real)
	if err != nil {
		return FileInfo{}, err
	}
	return toInfo(p, fi), nil
}

// Stat describes p, following symlinks that stay inside the root.
func (f *FS) Stat(p string) (FileInfo, error) {
	real, err := f.resolve(p)
	if err != nil {
		return FileInfo{}, err
	}
	fi, err := os.Stat(real)
	if err != nil {
		return FileInfo{}, err
	}
	return toInfo(path.Clean(p), fi), nil
}

func (f *FS) Exists(p string) bool { _, err := f.Lstat(p); return err == nil }

func (f *FS) open(p string) (*os.File, fs.FileInfo, error) {
	real, err := f.resolve(p)
	if err != nil {
		return nil, nil, err
	}
	// O_NONBLOCK so a FIFO cannot hang the scan; O_NOFOLLOW as a second guard.
	fd, err := os.OpenFile(real, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	st, err := fd.Stat()
	if err != nil {
		fd.Close()
		return nil, nil, err
	}
	if !st.Mode().IsRegular() {
		fd.Close()
		return nil, nil, ErrNotRegular
	}
	return fd, st, nil
}

// ReadFile reads a whole regular file of at most max bytes.
func (f *FS) ReadFile(p string, max int64) ([]byte, error) {
	fd, st, err := f.open(p)
	if err != nil {
		return nil, err
	}
	defer fd.Close()
	if st.Size() > max {
		return nil, ErrTooLarge
	}
	b, err := io.ReadAll(io.LimitReader(fd, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, ErrTooLarge
	}
	return b, nil
}

// ReadHead reads up to n bytes from the start of a regular file of any size.
func (f *FS) ReadHead(p string, n int) ([]byte, error) {
	fd, _, err := f.open(p)
	if err != nil {
		return nil, err
	}
	defer fd.Close()
	b := make([]byte, n)
	k, err := io.ReadFull(fd, b)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return b[:k], nil
}

// ReadDir lists up to limit entries of a directory (sorted by name), using
// lstat so symlinks are reported as symlinks.
func (f *FS) ReadDir(p string, limit int) ([]FileInfo, error) {
	real, err := f.resolve(p)
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(real)
	if err != nil {
		return nil, err
	}
	var out []FileInfo
	for _, e := range ents {
		if limit > 0 && len(out) >= limit {
			break
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, toInfo(path.Join(path.Clean(p), e.Name()), fi))
	}
	return out, nil
}

type Action int

const (
	Continue Action = iota
	SkipDir
	Stop
)

type WalkOpts struct {
	MaxDepth   int  // 0 = only the root's direct children
	MaxEntries int  // total entries visited before the walk is cut short
	SameDevice bool // do not descend into other filesystems
}

type WalkError struct {
	Path string
	Err  error
}

type WalkResult struct {
	Entries     int
	Truncated   bool
	Symlinks    int // symlinks seen and deliberately not followed
	OtherMounts []string
	Errors      []WalkError
}

// Walk visits the tree under root depth-first in name order. It never
// follows symlinks: they are passed to fn (Mode has ModeSymlink) and left
// alone. fn receives host-view paths and the depth (1 for direct children).
func (f *FS) Walk(root string, o WalkOpts, fn func(FileInfo, int) Action) (WalkResult, error) {
	var res WalkResult
	realRoot, err := f.resolve(root)
	if err != nil {
		return res, err
	}
	rst, err := os.Stat(realRoot)
	if err != nil {
		return res, err
	}
	if !rst.IsDir() {
		return res, fmt.Errorf("%s: not a directory", root)
	}
	rootDev := toInfo("", rst).Dev
	stopped := false

	var rec func(hostDir, realDir string, depth int)
	rec = func(hostDir, realDir string, depth int) {
		ents, err := os.ReadDir(realDir)
		if err != nil {
			res.Errors = append(res.Errors, WalkError{hostDir, err})
			return
		}
		for _, e := range ents {
			if stopped {
				return
			}
			if o.MaxEntries > 0 && res.Entries >= o.MaxEntries {
				res.Truncated, stopped = true, true
				return
			}
			fi, err := e.Info()
			if err != nil {
				continue
			}
			res.Entries++
			info := toInfo(path.Join(hostDir, e.Name()), fi)
			if info.IsSymlink() {
				res.Symlinks++
			}
			act := fn(info, depth)
			if act == Stop {
				stopped = true
				return
			}
			if !info.IsDir() || act == SkipDir || depth >= o.MaxDepth || info.IsSymlink() {
				continue
			}
			if o.SameDevice && info.Dev != rootDev {
				res.OtherMounts = append(res.OtherMounts, info.Path)
				continue
			}
			rec(info.Path, filepath.Join(realDir, e.Name()), depth+1)
		}
	}
	rec(path.Clean(root), realRoot, 1)
	return res, nil
}
