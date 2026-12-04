// Package scan runs all collectors and assembles the report.
package scan

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/aljaz-h/hopover/internal/backup"
	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/compose"
	"github.com/aljaz-h/hopover/internal/db"
	"github.com/aljaz-h/hopover/internal/docker"
	"github.com/aljaz-h/hopover/internal/host"
	"github.com/aljaz-h/hopover/internal/inventory"
	"github.com/aljaz-h/hopover/internal/jobs"
	"github.com/aljaz-h/hopover/internal/npm"
	"github.com/aljaz-h/hopover/internal/redact"
	"github.com/aljaz-h/hopover/internal/report"
	"github.com/aljaz-h/hopover/internal/sysinfo"
)

type Options struct {
	Root        string
	Collect     collect.Options
	ComposeDirs []string
	Runner      host.Runner // ignored (replaced by a denying runner) unless Root is "/"
	Version     string
	Now         func() time.Time
	Logf        func(string, ...any)

	testEnv func(*collect.Env) // tests only: lets a fixture tree behave like a live system
}

// Run performs a read-only scan and returns the sanitized report. It fails
// if a known secret pattern would end up in the report.
func Run(ctx context.Context, o Options) (*report.Report, error) {
	if o.Root == "" {
		o.Root = "/"
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	logf := func(f string, a ...any) {
		if o.Logf != nil {
			o.Logf("%s", redact.Text(fmt.Sprintf(f, a...)))
		}
	}
	fsys, err := host.NewFS(o.Root)
	if err != nil {
		return nil, fmt.Errorf("--root: %w", err)
	}
	runner := o.Runner
	if runner == nil {
		runner = host.DeniedRunner{}
	}
	env := collect.New(fsys, runner, o.Collect, logf)
	if o.testEnv != nil {
		o.testEnv(env)
	}
	opts := env.Opts

	r := &report.Report{SchemaVersion: report.SchemaVersion, ToolVersion: o.Version, GeneratedAt: o.Now().UTC().Format(time.RFC3339)}
	r.Host = sysinfo.Collect(ctx, env)

	snap := docker.Collect(ctx, env)
	r.Host.Docker = report.DockerInfo{Available: snap.Available, Version: snap.ServerVersion, ComposeVersion: snap.ComposeVersion}

	// One walk over the search roots.
	inv := inventory.New()
	roots := dedupe(append(append([]string(nil), opts.SearchRoots...), o.ComposeDirs...))
	wo := host.WalkOpts{MaxDepth: opts.MaxDepth, MaxEntries: opts.MaxEntries, SameDevice: true}
	for _, root := range roots {
		inv.Walk(env, root, wo)
	}

	res := compose.Build(ctx, env, snap, inv)
	r.ComposeProjects, r.UnmanagedContainers = res.Projects, res.Unmanaged
	r.Volumes = compose.Volumes(ctx, env, snap, res)
	r.Networks = compose.Networks(snap)
	units := db.Units(res.Projects, res.Unmanaged)

	// Second walk: data directories that live outside the search roots.
	mo := host.WalkOpts{MaxDepth: opts.MaxDepth, MaxEntries: 20000, SameDevice: false}
	for _, root := range mountRoots(env, units, snap, roots) {
		inv.Walk(env, root, mo)
	}

	r.Databases = report.Databases{Postgres: db.Postgres(ctx, env, units), SQLite: db.SQLite(env, units, inv)}
	r.NginxProxyManager = npm.Detect(ctx, env, units)

	an := jobs.NewAnalyzer(env)
	r.Jobs = jobs.Collect(ctx, env, an)
	referenced := map[string]bool{}
	for _, j := range r.Jobs {
		for _, s := range j.Scripts {
			referenced[s] = true
			for _, sub := range an.Scripts[s].Sourced {
				referenced[sub] = true
			}
		}
	}
	for _, p := range inventory.SortedKeys(inv.Scripts) {
		an.Script(p, "", 0)
	}
	r.Backups = backup.Detect(backup.Input{Env: env, Jobs: r.Jobs, Scripts: an.Scripts, Referenced: referenced, Inv: inv,
		Units: units, Volumes: r.Volumes, Now: o.Now()})
	keep := map[string]bool{}
	for p := range referenced {
		keep[p] = true
	}
	for _, b := range r.Backups {
		if b.Kind == "script" {
			keep[b.Path] = true
		}
	}
	r.Scripts = []report.Script{}
	for _, p := range inventory.SortedKeys(an.Scripts) {
		if keep[p] {
			r.Scripts = append(r.Scripts, *an.Scripts[p])
		}
	}

	scriptWarnings(env, r)
	attention(env, r)

	r.Scan = report.ScanInfo{Root: fsys.Root(), Live: env.Live, RunAsRoot: env.EUID == 0,
		Sizes: !opts.NoSizes && env.Live, SearchRoots: roots,
		Limits:  report.Limits{MaxDepth: opts.MaxDepth, MaxEntries: opts.MaxEntries, MaxFileBytes: opts.MaxFileBytes},
		Partial: env.Partials(), StockJobsSkip: env.StockSkip}
	r.Attention = env.Attn
	normalize(r)
	report.Normalize(r)

	hits, err := redact.Sanitize(r)
	if err != nil {
		return nil, err
	}
	for _, h := range hits {
		r.Attention = append(r.Attention, report.Attention{Severity: "warn", Area: "redaction", Item: h.Path,
			Message: "a value that looks like a secret was removed from the report"})
	}
	sort.SliceStable(r.Attention, func(i, j int) bool {
		a, b := r.Attention[i], r.Attention[j]
		if a.Severity != b.Severity {
			return a.Severity == "warn"
		}
		if a.Area != b.Area {
			return a.Area < b.Area
		}
		return a.Item < b.Item
	})
	return r, nil
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range in {
		p = path.Clean(p)
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func mountRoots(env *collect.Env, units []db.Unit, snap *docker.Snapshot, walked []string) []string {
	cands := map[string]bool{}
	for _, u := range units {
		for _, m := range u.Mounts {
			if m.Type == "bind" && m.Exists {
				cands[m.Source] = true
			}
		}
	}
	for _, v := range snap.Volumes {
		if v.Mountpoint != "" {
			cands[v.Mountpoint] = true
		}
	}
	var out []string
	for _, p := range inventory.SortedKeys(cands) {
		if collect.IsVirtualPath(p) {
			continue
		}
		covered := false
		for _, w := range walked {
			covered = covered || p == w || strings.HasPrefix(p, w+"/")
		}
		if covered {
			continue
		}
		if fi, err := env.FS.Lstat(p); err == nil && fi.IsDir() && !fi.IsSymlink() {
			out = append(out, p)
		}
	}
	return out
}

// attention adds cross-cutting warnings that need the whole picture.
func attention(env *collect.Env, r *report.Report) {
	for _, j := range r.Jobs {
		if len(j.Missing) > 0 {
			env.Warn("jobs", j.ID, "depends on something missing on this host: "+strings.Join(j.Missing, ", "))
		}
	}
	if !r.Host.Docker.Available && env.Live && (len(r.ComposeProjects) > 0) {
		env.Warn("docker", "daemon", "compose files were found on disk but Docker is not reachable; running state and images are unknown")
	}
	v4, v6 := 0, 0
	for _, a := range r.Host.Addresses {
		if a.Family == "ipv4" {
			v4++
		} else {
			v6++
		}
	}
	if v4+v6 > 0 {
		env.Info("network", "addresses", fmt.Sprintf("this server has %d IPv4 and %d IPv6 address(es); the new server will differ: DNS records, firewall rules, allow-lists and hard-coded IPs must be updated", v4, v6))
	}
	for _, d := range r.Host.Disks {
		if d.TotalBytes > 0 && float64(d.UsedBytes)/float64(d.TotalBytes) > 0.9 {
			env.Warn("disks", d.MountPoint, fmt.Sprintf("filesystem is %d%% full", 100*d.UsedBytes/d.TotalBytes))
		}
	}
}

func normalize(r *report.Report) {
	if r.ComposeProjects == nil {
		r.ComposeProjects = []report.ComposeProject{}
	}
	if r.UnmanagedContainers == nil {
		r.UnmanagedContainers = []report.UnmanagedContainer{}
	}
	if r.Volumes == nil {
		r.Volumes = []report.Volume{}
	}
	if r.Networks == nil {
		r.Networks = []report.Network{}
	}
	if r.NginxProxyManager == nil {
		r.NginxProxyManager = []report.NPMInstance{}
	}
	if r.Databases.Postgres == nil {
		r.Databases.Postgres = []report.Postgres{}
	}
	if r.Databases.SQLite == nil {
		r.Databases.SQLite = []report.SQLite{}
	}
	if r.Attention == nil {
		r.Attention = []report.Attention{}
	}
	if r.Scan.Partial == nil {
		r.Scan.Partial = []report.Partial{}
	}
}

// scriptWarnings reports inline credentials and loose permissions, but only
// for scripts that matter: those run by a job or detected as backups.
func scriptWarnings(env *collect.Env, r *report.Report) {
	creds := map[string]report.CredFile{}
	for _, s := range r.Scripts {
		for _, sr := range s.SecretRefs {
			env.Warn("secrets", sr.Where, "inline credential ("+sr.Name+") written in a script; the value is not recorded. Prefer a protected credentials file.")
		}
		for _, c := range s.Credentials {
			creds[c.Path] = c
		}
	}
	for _, j := range r.Jobs {
		for _, c := range j.Credentials {
			creds[c.Path] = c
		}
	}
	for _, p := range inventory.SortedKeys(creds) {
		c := creds[p]
		if c.Exists && len(c.Mode) >= 2 && c.Mode[len(c.Mode)-2:] != "00" {
			env.Warn("secrets", p, "credential file ("+c.Kind+") is readable by group or others (mode "+c.Mode+")")
		}
	}
}
