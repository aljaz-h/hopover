// Package selection turns a scan report into a list of selectable items and
// checks a choice against what the report says about dependencies.
//
// It is pure logic: no file or network access beyond Load/Save, and it never
// runs commands. The report is already free of secret values; nothing here
// adds any.
package selection

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/aljaz-h/hopover/internal/report"
)

const SchemaVersion = 1

// Item groups.
const (
	GroupProject   = "Compose projects"
	GroupContainer = "Containers needing manual work"
	GroupPostgres  = "PostgreSQL"
	GroupSQLite    = "SQLite databases"
	GroupNPM       = "Nginx Proxy Manager"
	GroupVolume    = "Volumes"
	GroupJob       = "Scheduled jobs"
	GroupBackup    = "Backups"
)

// Item is one thing the user can choose to migrate.
type Item struct {
	ID        string   `json:"id"`
	Group     string   `json:"group"`
	Name      string   `json:"name"`
	Detail    string   `json:"detail,omitempty"`
	State     string   `json:"state,omitempty"`
	SizeBytes int64    `json:"size_bytes"`
	SizeKnown bool     `json:"size_known"`
	Default   bool     `json:"default"` // preselected
	Tags      []string `json:"tags,omitempty"`
	Manual    bool     `json:"manual,omitempty"` // cannot be migrated automatically
	Summary   string   `json:"summary,omitempty"`
}

// Warning is a finding about the current choice.
type Warning struct {
	Severity string   `json:"severity"` // error | warn | info
	Item     string   `json:"item,omitempty"`
	Message  string   `json:"message"`
	Suggest  []string `json:"suggest,omitempty"` // ids that fix it when selected
}

// Result is what Evaluate returns.
type Result struct {
	Warnings     []Warning `json:"warnings"`
	Selected     int       `json:"selected"`
	TotalBytes   int64     `json:"total_bytes"`
	UnknownSizes int       `json:"unknown_sizes"`
	// NothingRunning: projects are selected, but the scan saw none of them running. A scan
	// without access to Docker looks like that, and a migration made from it starts nothing.
	NothingRunning bool `json:"nothing_running,omitempty"`
}

// File is the saved selection.
type File struct {
	SchemaVersion int      `json:"schema_version"`
	ReportTime    string   `json:"report_generated_at"`
	Selected      []string `json:"selected"`
	// Known lists every item id that existed when the selection was saved,
	// so a later scan can tell new items from items that were left out.
	Known []string `json:"known,omitempty"`
}

// Index holds a report and the lookups built from it.
type Index struct {
	R     *report.Report
	Items []Item
	byID  map[string]*Item

	projects map[string]*report.ComposeProject // by name
	volumes  map[string]*report.Volume         // by id
}

// Build indexes the report.
func Build(r *report.Report) *Index {
	x := &Index{R: r, byID: map[string]*Item{}, projects: map[string]*report.ComposeProject{},
		volumes: map[string]*report.Volume{}}
	add := func(it Item) {
		it.Tags = append([]string(nil), it.Tags...)
		x.Items = append(x.Items, it)
	}

	for i := range r.ComposeProjects {
		p := &r.ComposeProjects[i]
		x.projects[p.Name] = p
		var tags []string
		if p.ManagedBy == "portainer" {
			tags = append(tags, "portainer")
		}
		if hasLocalBuild(p) {
			tags = append(tags, "local build")
		}
		add(Item{ID: p.ID, Group: GroupProject, Name: p.Name, Detail: p.WorkingDir, State: p.State,
			Default: true, Tags: tags})
	}
	for _, u := range r.UnmanagedContainers {
		add(Item{ID: u.ID, Group: GroupContainer, Name: u.Name, Detail: u.Image.Ref + " (" + u.Origin + ")",
			State: u.State, Manual: true, Tags: []string{u.Origin}})
	}
	for _, p := range r.Databases.Postgres {
		name := p.Container
		if name == "" {
			name = p.Cluster
		}
		add(Item{ID: p.ID, Group: GroupPostgres, Name: name, Detail: "PostgreSQL " + p.Version + " (" + p.Location + "), dump and restore",
			State: runState(p.Running), SizeBytes: p.SizeBytes, SizeKnown: p.SizeKnown, Default: true})
	}
	for _, s := range r.Databases.SQLite {
		sz := s.SizeBytes
		for _, e := range s.Related {
			sz += e.SizeBytes
		}
		add(Item{ID: s.ID, Group: GroupSQLite, Name: s.Path, Detail: "copied after the app is stopped",
			State: runState(s.AppRunning), SizeBytes: sz, SizeKnown: true, Default: true})
	}
	for _, n := range r.NginxProxyManager {
		add(Item{ID: n.ID, Group: GroupNPM, Name: n.Container, Detail: "version " + n.Version + ", data + Let's Encrypt + database",
			State: runState(n.Running), SizeBytes: n.DataSize + n.LESize, SizeKnown: n.SizesKnown, Default: true})
	}
	for i := range r.Volumes {
		v := &r.Volumes[i]
		x.volumes[v.ID] = v
		add(Item{ID: v.ID, Group: GroupVolume, Name: v.Name, Detail: v.Reason, State: v.Status,
			SizeBytes: v.SizeBytes, SizeKnown: v.SizeKnown,
			Default: v.Status != "orphaned" && !v.Anonymous, Tags: volTags(v)})
	}
	for _, j := range r.Jobs {
		add(Item{ID: j.ID, Group: GroupJob, Name: j.Command, Detail: j.Kind + " " + j.Schedule + " (" + j.Source + ")",
			State: map[bool]string{true: "enabled", false: "disabled"}[j.Enabled], Default: j.Enabled})
	}
	for _, b := range r.Backups {
		add(Item{ID: b.ID, Group: GroupBackup, Name: b.Name, Detail: b.Path, State: b.Confidence + " confidence",
			Default: b.Confidence == "high", Tags: b.Tools})
	}
	for i := range x.Items {
		x.byID[x.Items[i].ID] = &x.Items[i]
	}
	x.fillProjects()
	return x
}

func runState(b bool) string {
	if b {
		return "running"
	}
	return "stopped"
}

func hasLocalBuild(p *report.ComposeProject) bool {
	for _, s := range p.Services {
		if s.Image.Source == "local-build" {
			return true
		}
	}
	return false
}

func volTags(v *report.Volume) []string {
	var t []string
	if v.Anonymous {
		t = append(t, "anonymous")
	}
	if v.Status == "orphaned" {
		t = append(t, "orphaned")
	}
	return t
}

// Defaults returns the ids that start selected.
func (x *Index) Defaults() []string {
	var out []string
	for _, it := range x.Items {
		if it.Default {
			out = append(out, it.ID)
		}
	}
	return out
}

// Has reports whether id is a known item.
func (x *Index) Has(id string) bool { _, ok := x.byID[id]; return ok }

// Evaluate checks the selection. Unknown ids are reported as errors.
func (x *Index) Evaluate(selected []string) Result {
	sel := map[string]bool{}
	for _, id := range selected {
		sel[id] = true
	}
	res := Result{Warnings: []Warning{}}
	warn := func(sev, item, msg string, suggest ...string) {
		sort.Strings(suggest)
		res.Warnings = append(res.Warnings, Warning{Severity: sev, Item: item, Message: msg, Suggest: suggest})
	}
	ids := make([]string, 0, len(sel))
	for id := range sel {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if _, ok := x.byID[id]; !ok {
			warn("error", id, "unknown item: it is not in the report")
			delete(sel, id)
			continue
		}
		res.Selected++
	}
	res.TotalBytes, res.UnknownSizes = x.total(sel)
	r := x.R

	// Compose projects.
	picked, running := 0, 0
	for i := range r.ComposeProjects {
		p := &r.ComposeProjects[i]
		if sel[p.ID] {
			picked++
			if p.State != "stopped" {
				running++
			}
			x.checkProject(p, sel, warn)
		} else {
			for _, vid := range p.Volumes {
				if sel[vid] {
					warn("warn", vid, fmt.Sprintf("volume belongs to project %q, which is not selected: its data would arrive with nothing to use it", p.Name), p.ID)
				}
			}
		}
	}
	res.NothingRunning = picked > 0 && running == 0
	// Databases.
	for _, p := range r.Databases.Postgres {
		var dep []string
		for _, d := range p.Dependents {
			if pr := x.projects[strings.SplitN(d, "/", 2)[0]]; pr != nil && !sel[pr.ID] {
				dep = append(dep, pr.ID)
			}
		}
		if sel[p.ID] {
			if len(dep) > 0 {
				warn("warn", p.ID, "apps that use this database are not selected ("+strings.Join(p.Dependents, ", ")+"): they will have no data source on the new server", dep...)
			}
			if p.Running {
				warn("info", p.ID, "dumped at cutover with pg_dump/pg_dumpall; the new server restores it into the same major version "+p.Version)
			}
			if p.Project != "" {
				if pr := x.projects[p.Project]; pr != nil && !sel[pr.ID] {
					warn("warn", p.ID, fmt.Sprintf("database runs inside project %q, which is not selected", p.Project), pr.ID)
				}
			}
		} else if p.Project != "" {
			if pr := x.projects[p.Project]; pr != nil && sel[pr.ID] {
				warn("error", pr.ID, fmt.Sprintf("project %q needs its PostgreSQL service, but its database is not selected", p.Project), p.ID)
			}
		}
	}
	for _, s := range r.Databases.SQLite {
		if !sel[s.ID] {
			if s.Owner != nil && s.Owner.Project != "" {
				if pr := x.projects[s.Owner.Project]; pr != nil && sel[pr.ID] {
					warn("warn", pr.ID, fmt.Sprintf("project %q uses SQLite file %s, which is not selected: it would start with an empty database", s.Owner.Project, s.Path), s.ID)
				}
			}
			continue
		}
		if s.AppRunning {
			warn("info", s.ID, "the app that uses this file is running; it is stopped at cutover and the file copied afterwards, together with its -wal/-shm/-journal files")
		}
		if s.WALMode && len(s.Related) == 0 {
			warn("info", s.ID, "database is in WAL mode; the copy must happen after the app is stopped so the WAL is checkpointed")
		}
		if s.Owner != nil && s.Owner.Project != "" {
			if pr := x.projects[s.Owner.Project]; pr != nil && !sel[pr.ID] {
				warn("warn", s.ID, fmt.Sprintf("file belongs to project %q, which is not selected", s.Owner.Project), pr.ID)
			}
		}
	}
	for _, n := range r.NginxProxyManager {
		if !sel[n.ID] {
			continue
		}
		warn("info", n.ID, "same Nginx Proxy Manager version is kept ("+orUnknown(n.Version)+"); config changes are made later through its API after you approve a diff")
		if n.Version == "" || !n.Image.Pinned {
			warn("warn", n.ID, "the exact running version could not be pinned: check it before migrating")
		}
		if n.DBType == "mysql" || n.DBType == "unknown" {
			warn("warn", n.ID, "database type is "+n.DBType+": only the SQLite database is handled automatically")
		}
		if n.Project != "" {
			if pr := x.projects[n.Project]; pr != nil && !sel[pr.ID] {
				warn("warn", n.ID, fmt.Sprintf("runs in project %q, which is not selected", n.Project), pr.ID)
			}
		}
		if n.AdminPort != "" {
			warn("info", n.ID, "the admin UI port is published; on the new server it is bound to localhost only")
		}
	}
	// Manual containers.
	for _, u := range r.UnmanagedContainers {
		if sel[u.ID] {
			warn("warn", u.ID, "started with docker run or Portainer: Hopover cannot recreate it automatically. You must set it up by hand ("+u.Reason+")")
		}
	}
	// Volumes.
	for i := range r.Volumes {
		v := &r.Volumes[i]
		if !sel[v.ID] {
			continue
		}
		switch v.Status {
		case "orphaned":
			warn("warn", v.ID, "no container or project uses this volume: it is probably leftover data")
		case "stopped-container", "declared-stopped-project":
			warn("info", v.ID, "used only by something that is stopped; copy is safe now but data may be stale")
		}
		if v.Anonymous {
			warn("info", v.ID, "anonymous volume: it has no stable name, so it is recreated by its container, not by name")
		}
		if !v.SizeKnown {
			warn("info", v.ID, "size is unknown: check free disk space on the new server")
		}
	}
	// Jobs.
	for _, j := range r.Jobs {
		if !sel[j.ID] {
			continue
		}
		if len(j.Missing) > 0 {
			warn("warn", j.ID, "job needs things that are not installed on this server: "+strings.Join(j.Missing, ", "))
		}
		if len(j.Credentials) > 0 || len(j.SecretRefs) > 0 {
			warn("warn", j.ID, "job uses credentials; their values are not in the report, so you must provide them on the new server")
		}
		for _, c := range j.Containers {
			if pr := x.projectOfContainer(c); pr != nil && !sel[pr.ID] {
				warn("warn", j.ID, fmt.Sprintf("job works on container %s from project %q, which is not selected", c, pr.Name), pr.ID)
			}
		}
	}
	if n := countSel(sel, r.Jobs); n > 0 {
		warn("info", "", fmt.Sprintf("%d selected job(s) stay disabled on the new server until you have tested them; on the old server they are disabled only at cutover", n))
	}
	// Backups.
	for _, b := range r.Backups {
		if sel[b.ID] && b.Confidence == "low" {
			warn("info", b.ID, "low-confidence backup match: "+strings.Join(b.Reasons, "; "))
		}
	}
	if res.Selected == 0 {
		warn("warn", "", "nothing is selected")
	}
	if res.UnknownSizes > 0 {
		warn("info", "", fmt.Sprintf("%d selected item(s) have an unknown size: total is a lower bound", res.UnknownSizes))
	}
	sort.SliceStable(res.Warnings, func(i, j int) bool { return sevRank(res.Warnings[i].Severity) < sevRank(res.Warnings[j].Severity) })
	return res
}

func (x *Index) checkProject(p *report.ComposeProject, sel map[string]bool, warn func(sev, item, msg string, suggest ...string)) {
	for _, vid := range p.Volumes {
		if !sel[vid] {
			name := vid
			if v := x.volumes[vid]; v != nil {
				name = v.Name
			}
			warn("warn", p.ID, fmt.Sprintf("project %q uses volume %s, which is not selected: its data would not be copied", p.Name, name), vid)
		}
	}
	for _, n := range p.Networks {
		if n.External {
			sev := "info"
			msg := fmt.Sprintf("uses external network %q: it is created on the new server before the project starts", n.Name)
			if !n.Exists {
				sev = "warn"
				msg = fmt.Sprintf("uses external network %q, which does not exist on this server: the project may already be broken", n.Name)
			}
			warn(sev, p.ID, msg)
		}
	}
	for _, s := range p.Services {
		switch s.Image.Source {
		case "local-build":
			msg := fmt.Sprintf("service %s runs a locally built image: the build context must be copied and rebuilt", s.Name)
			if s.Image.Build != nil && s.Image.Build.GitCommit != "" {
				msg += " (commit " + short(s.Image.Build.GitCommit) + "; uncommitted changes cannot be ruled out)"
			} else {
				msg += " (no git commit found; uncommitted changes cannot be ruled out)"
			}
			warn("warn", p.ID, msg)
		case "unknown":
			warn("warn", p.ID, fmt.Sprintf("service %s: image source is unknown", s.Name))
		}
		if s.Image.Source == "registry" && !s.Image.Pinned {
			warn("warn", p.ID, fmt.Sprintf("service %s: the exact running image version is unknown; the new server may pull a different one", s.Name))
		}
		if s.Privileged {
			warn("info", p.ID, fmt.Sprintf("service %s runs privileged", s.Name))
		}
		for _, m := range s.Mounts {
			if m.Type == "bind" && !m.Exists {
				warn("warn", p.ID, fmt.Sprintf("service %s binds %s, which does not exist on this server", s.Name, m.Source))
			}
		}
	}
	for _, f := range p.EnvFiles {
		if len(f.SecretKeys) > 0 {
			warn("info", p.ID, fmt.Sprintf("%s holds %d secret value(s); they are copied as-is and never shown or stored in reports", f.Path, len(f.SecretKeys)))
		}
	}
	if p.ManagedBy == "portainer" {
		warn("warn", p.ID, "managed by Portainer: compose files come from Portainer's data folder and Portainer itself must be handled separately")
	}
	if p.State == "stopped" {
		warn("info", p.ID, "project is stopped: it is copied but not started on the new server")
	}
}

func (x *Index) projectOfContainer(name string) *report.ComposeProject {
	for i := range x.R.ComposeProjects {
		p := &x.R.ComposeProjects[i]
		for _, s := range p.Services {
			for _, c := range s.Containers {
				if c.Name == name {
					return p
				}
			}
		}
	}
	return nil
}

func sevRank(s string) int {
	switch s {
	case "error":
		return 0
	case "warn":
		return 1
	}
	return 2
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// ---- files ------------------------------------------------------------------

// MaxReportBytes bounds the report that is loaded.
const MaxReportBytes = 64 << 20

// LoadReport reads a report written by `hopover scan`.
func LoadReport(path string) (*report.Report, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxReportBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxReportBytes {
		return nil, fmt.Errorf("%s is larger than %d MiB", path, MaxReportBytes>>20)
	}
	var r report.Report
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s is not a Hopover report: %w", path, err)
	}
	// The time is copied into the selection and into a comment of the generated script, so it must
	// be a time and nothing else (a newline in it would start a new line of a root script).
	if t, err := time.Parse(time.RFC3339, r.GeneratedAt); err != nil || t.Format(time.RFC3339) != r.GeneratedAt {
		return nil, fmt.Errorf("%s is not a Hopover report: generated_at is not a time", path)
	}
	if r.SchemaVersion != report.SchemaVersion {
		return nil, fmt.Errorf("%s has schema version %d; this build reads version %d", path, r.SchemaVersion, report.SchemaVersion)
	}
	return &r, nil
}

// Save writes the selection with mode 0600, refusing symlinks and
// non-regular files. Unknown ids are rejected.
func (x *Index) Save(path string, selected []string) error {
	seen := map[string]bool{}
	var ids []string
	for _, id := range selected {
		if !x.Has(id) {
			return fmt.Errorf("unknown item %q", id)
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	known := make([]string, 0, len(x.Items))
	for _, it := range x.Items {
		known = append(known, it.ID)
	}
	sort.Strings(known)
	f := File{SchemaVersion: SchemaVersion, ReportTime: x.R.GeneratedAt, Selected: ids, Known: known}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("%s exists and is not a regular file", path)
	}
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, fs.FileMode(0o600))
	if err != nil {
		return err
	}
	if err := out.Chmod(0o600); err != nil {
		out.Close()
		return err
	}
	if _, err := out.Write(append(b, '\n')); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// LoadSelection reads a saved selection.
func LoadSelection(path string) (*File, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f File
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	if f.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("selection schema version %d is not supported", f.SchemaVersion)
	}
	return &f, nil
}

func countSel(sel map[string]bool, jobs []report.Job) int {
	n := 0
	for _, j := range jobs {
		if sel[j.ID] {
			n++
		}
	}
	return n
}
