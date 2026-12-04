// Package collect holds the state shared by all collectors: the host
// handle, options, the partial/attention bookkeeping and cached sizes.
package collect

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aljaz-h/hopover/internal/host"
	"github.com/aljaz-h/hopover/internal/redact"
	"github.com/aljaz-h/hopover/internal/report"
)

type Options struct {
	NoSizes      bool
	SearchRoots  []string // host paths walked for compose files, scripts, databases, dumps
	MaxDepth     int
	MaxEntries   int
	MaxFileBytes int64
	SizeTimeout  time.Duration
	Verbose      bool
}

func DefaultOptions() Options {
	return Options{
		SearchRoots:  []string{"/home", "/srv", "/opt", "/root", "/var/www"},
		MaxDepth:     6,
		MaxEntries:   200000,
		MaxFileBytes: 256 << 10,
		SizeTimeout:  120 * time.Second,
	}
}

type Env struct {
	FS   *host.FS
	Run  host.Runner
	Live bool
	EUID int // effective uid of the scanner (root sees more)
	Opts Options
	Logf func(format string, args ...any)

	partial   []report.Partial
	partialOK map[string]bool
	perm      map[string][]string // section -> unreadable paths
	Attn      []report.Attention
	attnOK    map[string]bool
	sizes     map[string]sizeRes
	owners    map[string]ownerRes
	StockSkip int
}

type sizeRes struct {
	n  int64
	ok bool
}
type ownerRes struct {
	o       []report.Owner
	sampled bool
}

func New(fsys *host.FS, run host.Runner, opts Options, logf func(string, ...any)) *Env {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	e := &Env{FS: fsys, Run: run, Live: fsys.Live(), EUID: os.Geteuid(), Opts: opts, Logf: logf,
		partialOK: map[string]bool{}, perm: map[string][]string{}, attnOK: map[string]bool{},
		sizes: map[string]sizeRes{}, owners: map[string]ownerRes{}}
	if !e.Live {
		e.Run = host.DeniedRunner{} // enforced here, whatever the caller passed
	}
	return e
}

// Exec runs an allowlisted command. All errors that leave this function
// have been scrubbed.
func (e *Env) Exec(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := e.Run.Run(ctx, host.Cmd{Name: name, Args: args})
	if err != nil {
		err = &scrubbed{msg: redact.Text(err.Error()), err: err}
	}
	return out, err
}

// scrubbed is an error whose message has been scrubbed of secrets but which
// still unwraps to the original (so errors.Is keeps working).
type scrubbed struct {
	msg string
	err error
}

func (s *scrubbed) Error() string { return s.msg }
func (s *scrubbed) Unwrap() error { return s.err }

// AddPartial records that a section could not be fully collected.
func (e *Env) AddPartial(section, reason string) {
	reason = redact.Text(reason)
	k := section + "\x00" + reason
	if e.partialOK[k] {
		return
	}
	e.partialOK[k] = true
	e.partial = append(e.partial, report.Partial{Section: section, Reason: reason})
}

// FileErr classifies a filesystem error: missing files are normal; permission
// problems make the section partial; anything else is logged.
func (e *Env) FileErr(section, p string, err error) {
	switch {
	case err == nil, errors.Is(err, fs.ErrNotExist):
	case errors.Is(err, fs.ErrPermission):
		e.perm[section] = append(e.perm[section], p)
	case errors.Is(err, host.ErrEscape):
		e.Info(section, p, "symlink pointing outside the scan root was not followed")
	case errors.Is(err, host.ErrTooLarge):
		e.Info(section, p, "file skipped: larger than the size limit")
	default:
		e.Logf("%s: %s: %v", section, p, err)
	}
}

// Partial returns the final partial list, folding permission errors in.
func (e *Env) Partials() []report.Partial {
	out := append([]report.Partial(nil), e.partial...)
	for sec, paths := range e.perm {
		sort.Strings(paths)
		out = append(out, report.Partial{Section: sec, Reason: fmt.Sprintf(
			"permission denied on %d path(s), e.g. %s (run as root for a complete scan)", len(paths), redact.Text(paths[0]))})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Section < out[j].Section })
	return out
}

func (e *Env) attn(sev, area, item, msg string) {
	a := report.Attention{Severity: sev, Area: area, Item: redact.Text(item), Message: redact.Text(msg)}
	k := sev + "|" + area + "|" + a.Item + "|" + a.Message
	if e.attnOK[k] {
		return
	}
	e.attnOK[k] = true
	e.Attn = append(e.Attn, a)
}

func (e *Env) Warn(area, item, msg string) { e.attn("warn", area, item, msg) }
func (e *Env) Info(area, item, msg string) { e.attn("info", area, item, msg) }

var noSize = []string{"/proc", "/sys", "/dev", "/run", "/var/run"}

// Size returns the disk usage of a directory (du -sx, run at idle priority)
// or the size of a file. ok is false when the size is unknown.
func (e *Env) Size(ctx context.Context, p string) (int64, bool) {
	if e.Opts.NoSizes {
		return 0, false
	}
	if !e.Live {
		e.AddPartial("sizes", "sizes are not measured when --root is not /")
		return 0, false
	}
	p = path.Clean(p)
	if r, ok := e.sizes[p]; ok {
		return r.n, r.ok
	}
	n, ok := e.measure(ctx, p)
	e.sizes[p] = sizeRes{n, ok}
	return n, ok
}

func (e *Env) measure(ctx context.Context, p string) (int64, bool) {
	if p == "/" {
		return 0, false
	}
	for _, pre := range noSize {
		if p == pre || strings.HasPrefix(p, pre+"/") {
			return 0, false
		}
	}
	fi, err := e.FS.Lstat(p)
	if err != nil {
		e.FileErr("sizes", p, err)
		return 0, false
	}
	if fi.IsSymlink() {
		return 0, false
	}
	if !fi.IsDir() {
		return fi.Size, fi.IsRegular()
	}
	cctx, cancel := context.WithTimeout(ctx, e.Opts.SizeTimeout)
	defer cancel()
	out, err := e.Exec(cctx, "du", "-sx", "--block-size=1", "--", p)
	if err != nil && len(out) == 0 {
		e.AddPartial("sizes", "du failed or timed out for some paths: "+err.Error())
		return 0, false
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return 0, false
	}
	n, perr := strconv.ParseInt(f[0], 10, 64)
	if perr != nil {
		return 0, false
	}
	if err != nil { // du exits non-zero when some subdirectories were unreadable
		e.AddPartial("sizes", "some directories could not be read by du; sizes may be too small")
	}
	return n, true
}

const ownerMaxEntries, ownerMaxDepth = 5000, 4

// Owners summarizes the numeric uid:gid found in a path's data. It samples
// at most 5000 entries to four levels deep and says when it did.
func (e *Env) Owners(p string) ([]report.Owner, bool) {
	p = path.Clean(p)
	if r, ok := e.owners[p]; ok {
		return r.o, r.sampled
	}
	counts := map[[2]uint32]int{}
	fi, err := e.FS.Lstat(p)
	if err != nil {
		e.FileErr("ownership", p, err)
		return nil, false
	}
	counts[[2]uint32{fi.UID, fi.GID}]++
	sampled := false
	if fi.IsDir() && !fi.IsSymlink() {
		res, err := e.FS.Walk(p, host.WalkOpts{MaxDepth: ownerMaxDepth, MaxEntries: ownerMaxEntries}, func(i host.FileInfo, depth int) host.Action {
			counts[[2]uint32{i.UID, i.GID}]++
			if i.IsDir() && depth >= ownerMaxDepth {
				sampled = true
			}
			return host.Continue
		})
		if err != nil {
			e.FileErr("ownership", p, err)
		}
		for _, we := range res.Errors {
			e.FileErr("ownership", we.Path, we.Err)
		}
		sampled = sampled || res.Truncated
	}
	var out []report.Owner
	for k, n := range counts {
		out = append(out, report.Owner{UID: k[0], GID: k[1], Count: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		if out[i].UID != out[j].UID {
			return out[i].UID < out[j].UID
		}
		return out[i].GID < out[j].GID
	})
	if len(out) > 10 {
		out = out[:10]
	}
	e.owners[p] = ownerRes{out, sampled}
	return out, sampled
}

// IsVirtualPath reports paths that are kernel/runtime views, not data.
func IsVirtualPath(p string) bool {
	for _, pre := range noSize {
		if p == pre || strings.HasPrefix(p, pre+"/") {
			return true
		}
	}
	return p == "/"
}
