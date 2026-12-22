package migrate

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/aljaz-h/hopover/internal/report"
)

func (g *gen) projByName(n string) proj {
	for _, p := range g.projs {
		if p.p.Name == n {
			return p
		}
	}
	return proj{}
}

func (g *gen) pickProjects() {
	n := 0
	for i := range g.r.ComposeProjects {
		p := &g.r.ComposeProjects[i]
		if !g.sel[p.ID] {
			continue
		}
		if p.ManagedBy == "portainer" {
			g.man("project %q is managed by Portainer: recreate the stack from Portainer on the new server (Hopover does not touch Portainer)", p.Name)
			continue
		}
		if !reName.MatchString(p.Name) || !okPath(p.WorkingDir) {
			g.man("project %q has a name or folder Hopover will not embed in a script: move it by hand", p.Name)
			continue
		}
		var files []string
		for _, f := range p.Files {
			if f.Active && okPath(f.Path) {
				files = append(files, f.Path)
			}
		}
		if len(files) == 0 {
			g.man("project %q has no readable compose file in the report: set it up by hand", p.Name)
			continue
		}
		n++
		pr := proj{n: n, p: p, files: files, running: map[string]bool{}}
		for _, s := range p.Services {
			for _, c := range s.Containers {
				if c.State == "running" {
					pr.running[s.Name] = true
				}
			}
			if !reName.MatchString(s.Name) {
				g.man("project %q: service %q has an unusual name; start it by hand", p.Name, s.Name)
				delete(pr.running, s.Name)
			}
		}
		if p.State == "stopped" {
			g.note("project %q is stopped on the old server: it is copied but not started", p.Name)
		}
		g.projs = append(g.projs, pr)
	}
}

func (g *gen) pickPostgres() []report.Postgres {
	var out []report.Postgres
	for _, pg := range g.r.Databases.Postgres {
		if !g.sel[pg.ID] {
			continue
		}
		if pg.Location != "container" || pg.Project == "" || pg.Service == "" || !reName.MatchString(pg.Container) {
			g.man("PostgreSQL %s runs on the host or outside a Compose project: dump it with pg_dumpall and restore it by hand into the same major version %s", pg.ID, pg.Version)
			continue
		}
		pr := g.projByName(pg.Project)
		if pr.p == nil || !reName.MatchString(pg.Service) {
			g.man("PostgreSQL %s belongs to a project Hopover does not handle: dump and restore it by hand", pg.ID)
			continue
		}
		if !pg.Running {
			g.man("PostgreSQL %s is stopped on the old server: its data folder is copied as files (it was not running, so no dump was possible); check that it starts cleanly and has the data you expect", pg.ID)
			continue
		}
		if pg.DataPath != "" {
			g.pgData[pg.DataPath] = true
		}
		out = append(out, pg)
	}
	return out
}

func reduce(in map[string]bool) []string {
	list := sortedKeys(in)
	var out []string
	for _, p := range list {
		covered := false
		for _, o := range out {
			if under(p, o) {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, p)
		}
	}
	return out
}

func (g *gen) copyPaths() []string {
	set := map[string]bool{}
	add := func(p, why string) {
		if !copyable(p) {
			if p != "" {
				g.man("%s %s is not copied by Hopover (system path or unusual name): move it by hand if you need it", why, p)
			}
			return
		}
		set[p] = true
	}
	for _, pr := range g.projs {
		add(pr.p.WorkingDir, "project folder")
		for _, f := range pr.files {
			add(f, "compose file")
		}
		for _, e := range pr.p.EnvFiles {
			if e.Exists {
				add(e.Path, "env file")
			}
		}
		for _, s := range pr.p.Services {
			for _, m := range s.Mounts {
				if m.Type != "bind" || !m.Exists || g.pgData[m.Source] {
					continue
				}
				if m.Source == "/var/run/docker.sock" || m.Source == "/etc/localtime" || m.Source == "/etc/timezone" {
					continue
				}
				add(m.Source, "bind mount")
			}
		}
	}
	for _, j := range g.r.Jobs {
		if !g.sel[j.ID] {
			continue
		}
		for _, s := range j.Scripts {
			if strings.HasPrefix(s, "/etc/cron.") {
				continue // the job itself: saved, not installed, until enable-jobs
			}
			add(s, "job script")
		}
	}
	// A backup folder the person ticked: the backup jobs write there, so it must exist
	// (and keep its older files) on the new server.
	for _, b := range g.r.Backups {
		if g.sel[b.ID] && b.Kind == "dump-folder" && b.Path != "" {
			add(b.Path, "backup folder")
		}
	}
	for _, sc := range g.r.Scripts {
		if g.usedByJob(sc.Path) {
			for _, x := range sc.Sourced {
				add(x, "sourced file")
			}
		}
	}
	for _, n := range g.r.NginxProxyManager {
		if g.sel[n.ID] {
			if n.DataPath != "" {
				add(n.DataPath, "Nginx Proxy Manager data")
			}
			if n.LetsEncrypt != "" {
				add(n.LetsEncrypt, "Let's Encrypt folder")
			}
		}
	}
	return reduce(set)
}

// exclFor lists the PostgreSQL data folders inside p: they are restored from a
// dump and must not be copied raw.
func (g *gen) exclFor(p string) string {
	var ex strings.Builder
	for _, x := range sortedKeys(g.pgData) {
		if okPath(x) && under(x, p) && x != p {
			ex.WriteString(" " + q(x))
		}
	}
	return ex.String()
}

func (g *gen) usedByJob(p string) bool {
	for _, j := range g.r.Jobs {
		if g.sel[j.ID] {
			for _, s := range j.Scripts {
				if s == p {
					return true
				}
			}
		}
	}
	return false
}

func (g *gen) pickVolumes() []report.Volume {
	var out []report.Volume
	for _, v := range g.r.Volumes {
		if !g.sel[v.ID] {
			continue
		}
		if v.Anonymous {
			g.note("anonymous volume %s is recreated by its container, not copied", shortName(v.Name))
			continue
		}
		if g.pgData[v.Mountpoint] {
			g.note("volume %s holds PostgreSQL data: restored from a dump, not copied raw", v.Name)
			continue
		}
		if !reName.MatchString(v.Name) || v.Mountpoint != "/var/lib/docker/volumes/"+v.Name+"/_data" {
			g.man("volume %q has a driver, name or location Hopover will not handle: copy it by hand", v.Name)
			continue
		}
		if v.Driver != "" && v.Driver != "local" {
			g.man("volume %q uses driver %q: recreate it by hand", v.Name, v.Driver)
			continue
		}
		out = append(out, v)
	}
	return out
}

func shortName(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func (g *gen) pickNetworks() []report.Network {
	by := map[string]report.Network{}
	for _, n := range g.r.Networks {
		by[n.Name] = n
	}
	seen := map[string]bool{}
	var out []report.Network
	for _, pr := range g.projs {
		for _, pn := range pr.p.Networks {
			if !pn.External || seen[pn.Name] {
				continue
			}
			seen[pn.Name] = true
			n, ok := by[pn.Name]
			if !ok || !reName.MatchString(n.Name) || !reName.MatchString(orStr(n.Driver, "bridge")) {
				g.man("external network %q of project %q: create it by hand (not found or unusual in the report)", pn.Name, pr.p.Name)
				continue
			}
			bad := false
			for _, s := range n.Subnets {
				if !reSub.MatchString(s) {
					bad = true
				}
			}
			if bad {
				g.man("external network %q has an unusual subnet: create it by hand", n.Name)
				continue
			}
			n.Driver = orStr(n.Driver, "bridge")
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func orStr(a, b string) string {
	if a == "" {
		return b
	}
	return a
}

func (g *gen) pickImages() []string {
	var out []string
	seen := map[string]bool{}
	add := func(line string) {
		if !seen[line] {
			seen[line] = true
			out = append(out, line)
		}
	}
	one := func(im report.Image, where string) {
		if !reImage.MatchString(im.Ref) {
			g.man("image %q (%s) has an unusual name: pull it by hand", im.Ref, where)
			return
		}
		switch {
		case im.Source == "local-build" && reID.MatchString(im.ID):
			add("ensure_local_image " + q(im.ID) + " " + q(im.Ref))
		case im.Source == "local-build":
			g.man("%s runs a locally built image whose ID is unknown: rebuild it from the copied context", where)
		case len(im.Digests) > 0 && reImage.MatchString(im.Digests[0]):
			add("ensure_image " + q(im.Digests[0]) + " " + q(im.Ref))
		default:
			g.note("%s: exact image version unknown, the tag %s is pulled as it is today", where, im.Ref)
			add("ensure_image " + q(im.Ref))
		}
	}
	for _, pr := range g.projs {
		for _, s := range pr.p.Services {
			if pr.running[s.Name] {
				one(s.Image, pr.p.Name+"/"+s.Name)
			}
		}
	}
	for _, n := range g.r.NginxProxyManager {
		if g.sel[n.ID] && n.Image.Ref != "" {
			one(n.Image, "Nginx Proxy Manager")
			if n.Project == "" {
				g.man("Nginx Proxy Manager runs with docker run: start it by hand on the new server with the same image (%s), bound so its admin UI (port 81) listens on 127.0.0.1 only, with the copied data and Let's Encrypt folders", n.Image.Ref)
			}
		}
	}
	return out
}

func (g *gen) stopList(db bool) []string {
	dbc := map[string]bool{}
	for _, pg := range g.r.Databases.Postgres {
		if g.sel[pg.ID] && pg.Location == "container" {
			dbc[pg.Container] = true
		}
	}
	var out []string
	seen := map[string]bool{}
	add := func(c string) {
		if reName.MatchString(c) && !seen[c] && dbc[c] == db {
			seen[c] = true
			out = append(out, c)
		}
	}
	for _, pr := range g.projs {
		order := pr.p.StartOrder
		for i := len(order) - 1; i >= 0; i-- {
			for _, s := range pr.p.Services {
				if s.Name != order[i] {
					continue
				}
				for _, c := range s.Containers {
					if c.State == "running" {
						add(c.Name)
					}
				}
			}
		}
	}
	// Selected containers outside the projects that hold data being copied
	// (Nginx Proxy Manager started with docker run, apps owning a SQLite file)
	// must stop too, or their files would be copied mid-write.
	for _, n := range g.r.NginxProxyManager {
		if g.sel[n.ID] && n.Running {
			add(n.Container)
		}
	}
	for _, s := range g.r.Databases.SQLite {
		if g.sel[s.ID] && s.AppRunning && s.Owner != nil {
			add(s.Owner.Container)
		}
	}
	return out
}

// copied reports whether a file is brought over: with a folder, or inside a copied volume.
func (g *gen) copied(p string) bool {
	if copyable(p) {
		return true
	}
	for _, v := range g.vols {
		if okPath(p) && under(p, v.Mountpoint) {
			return true
		}
	}
	return false
}

func (g *gen) sqliteFiles() []string {
	var out []string
	for _, s := range g.r.Databases.SQLite {
		if !g.sel[s.ID] {
			continue
		}
		if g.copied(s.Path) {
			out = append(out, s.Path)
		}
		for _, e := range s.Related {
			if g.copied(e.Path) {
				out = append(out, e.Path)
			}
		}
	}
	return out
}

func (g *gen) needBytes() int64 {
	var n int64
	for _, v := range g.r.Volumes {
		if g.sel[v.ID] && !g.pgData[v.Mountpoint] {
			n += v.SizeBytes
		}
	}
	seen := map[string]bool{}
	for _, pr := range g.projs {
		for _, s := range pr.p.Services {
			for _, m := range s.Mounts {
				if m.Type == "bind" && !seen[m.Source] && !g.pgData[m.Source] {
					seen[m.Source] = true
					n += m.SizeBytes
				}
			}
			if s.Image.Source == "local-build" {
				n += s.Image.SizeBytes
			} else {
				n += s.Image.SizeBytes
			}
		}
	}
	for _, pg := range g.r.Databases.Postgres {
		if g.sel[pg.ID] {
			n += 2 * pg.SizeBytes // dump + restored cluster
		}
	}
	return n
}

var rePort = regexp.MustCompile(`(?:^|[^0-9])([0-9]{1,5})(?:->|:[0-9]{1,5}(?:/|$))`)

func (g *gen) hostPorts() []int {
	seen := map[int]bool{}
	for _, pr := range g.projs {
		for _, s := range pr.p.Services {
			for _, ps := range s.Ports {
				if m := rePort.FindStringSubmatch(ps); m != nil {
					if n, _ := strconv.Atoi(m[1]); n > 0 && n < 65536 {
						seen[n] = true
					}
				}
			}
		}
	}
	var out []int
	for n := range seen {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

func (g *gen) finishManual() {
	for _, u := range g.r.UnmanagedContainers {
		if g.sel[u.ID] && u.Origin != "portainer-server" {
			g.man("container %q (docker run / Portainer, image %s): recreate it by hand; Hopover does not guess its run options", u.Name, u.Image.Ref)
		}
	}
	for _, p := range g.r.Databases.SQLite {
		if g.sel[p.ID] && !g.copied(p.Path) {
			g.man("SQLite file %s is outside what Hopover copies: copy it by hand after stopping its app", p.Path)
		}
	}
	for _, b := range g.r.Backups {
		if g.sel[b.ID] && b.Kind == "repository" && copyable(b.Path) {
			g.man("backup repository %s is not copied (it may be large and is meant to live elsewhere): move or re-create it deliberately", b.Path)
		}
	}
}

// ---- jobs ---------------------------------------------------------------------

type jobOp struct {
	kind, file, cmd, unit string
	line                  int
}

type jobPlan struct {
	keep        []string // files saved under jobs-pending
	disable     []jobOp
	install     []string
	uninstall   []string // undoes install on this server (rollback after enable-jobs)
	manualMerge []string
}

var reUnit = regexp.MustCompile(`^[A-Za-z0-9:_.@-]+\.timer$`)

func (g *gen) pickJobs() jobPlan {
	var jp jobPlan
	keep := map[string]bool{}
	for _, j := range g.r.Jobs {
		if !g.sel[j.ID] {
			continue
		}
		src, line := j.Source, 0
		if i := strings.LastIndex(src, ":"); i > 0 {
			if n, err := strconv.Atoi(src[i+1:]); err == nil {
				src, line = src[:i], n
			}
		}
		if !okPath(src) {
			g.man("job %s: source path is unusual; handle it by hand", j.ID)
			continue
		}
		switch {
		case j.Kind == "systemd-timer" && strings.Contains(src, "/systemd/user/"):
			// A user-level timer belongs to a user's own systemd instance. The system-wide commands below
			// would not see it on the old server (so it would keep running after cutover) nor enable it here.
			g.man("job %s: %s is a user-level systemd timer (owner %s). Hopover does not move those: stop it on the old server at cutover, and set it up for that user on this server with 'systemctl --user'", j.ID, src, orUnknown(j.Owner))
			continue
		case j.Kind == "systemd-timer":
			unit := path.Base(src)
			if !reUnit.MatchString(unit) {
				g.man("job %s: unit name is unusual; handle it by hand", j.ID)
				continue
			}
			keep[src] = true
			keep[strings.TrimSuffix(src, ".timer")+".service"] = true
			if j.Enabled {
				jp.disable = append(jp.disable, jobOp{kind: "timer", unit: unit})
			}
			jp.install = append(jp.install, fmt.Sprintf("install -m 0644 %s %s && { [ ! -f %s ] || install -m 0644 %s %s; } && systemctl daemon-reload && systemctl enable --now %s",
				st("jobs-pending", src), q(src), st("jobs-pending", strings.TrimSuffix(src, ".timer")+".service"), st("jobs-pending", strings.TrimSuffix(src, ".timer")+".service"), q(strings.TrimSuffix(src, ".timer")+".service"), q(unit)))
			jp.uninstall = append(jp.uninstall, fmt.Sprintf("systemctl disable --now %s >/dev/null 2>&1 || true; rm -f -- %s %s; systemctl daemon-reload", q(unit), q(src), q(strings.TrimSuffix(src, ".timer")+".service")))
		case line == 0 && regexp.MustCompile(`^/etc/cron\.(hourly|daily|weekly|monthly)/[^/]+$`).MatchString(src):
			keep[src] = true
			if j.Enabled {
				jp.disable = append(jp.disable, jobOp{kind: "chmod", file: src})
			}
			jp.install = append(jp.install, fmt.Sprintf("install -m 0755 %s %s", st("jobs-pending", src), q(src)))
			jp.uninstall = append(jp.uninstall, fmt.Sprintf("rm -f -- %s", q(src)))
		case line > 0 && strings.HasPrefix(src, "/etc/cron.d/"):
			keep[src] = true
			g.disableLine(&jp, j, src, line)
			jp.install = append(jp.install, fmt.Sprintf("install -m 0644 %s %s", st("jobs-pending", src), q(src)))
			jp.uninstall = append(jp.uninstall, fmt.Sprintf("rm -f -- %s", q(src)))
		case line > 0:
			keep[src] = true
			g.disableLine(&jp, j, src, line)
			jp.manualMerge = append(jp.manualMerge, fmt.Sprintf("MERGE BY HAND: line %d of %s (saved copy: <state dir>/jobs-pending%s) belongs in the same file on this server", line, src, src))
		default:
			g.man("job %s (%s): Hopover does not know how to move this kind of job", j.ID, j.Kind)
		}
	}
	jp.keep = sortedKeys(keep)
	return jp
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return safeComment(s)
}

func (g *gen) disableLine(jp *jobPlan, j report.Job, src string, line int) {
	if !j.Enabled {
		return
	}
	if strings.Contains(j.Command, "[REDACTED]") || strings.TrimSpace(j.Command) == "" {
		g.man("job %s: its command was redacted in the report, so Hopover cannot safely find its line: disable line %d of %s on the old server yourself at cutover", j.ID, line, src)
		return
	}
	jp.disable = append(jp.disable, jobOp{kind: "cronline", file: src, line: line, cmd: j.Command})
}

func key(f string) string { return strings.ReplaceAll(f, "/", "_") }

// st builds a double-quoted $STATE path followed by a single-quoted tail, so
// $STATE expands but report data never does.
func st(dir, rest string) string { return `"$STATE/` + dir + `"` + q(rest) }

// keepOnce records the original state of something before it is changed. It is
// written to a .part file and renamed, and never overwritten: a repeated step (after
// an interrupt) would otherwise save the already-changed state as the "original" and
// rollback would restore the wrong thing.
func keepOnce(dst, fetch string) string {
	return fmt.Sprintf(`[ -s %s ] || { %s >%s && [ -s %s ] && mv %s %s; } || die 'could not save the original state of a job; nothing was changed for it'`, dst, fetch, dst+`.part`, dst+`.part`, dst+`.part`, dst)
}

func (o jobOp) disableCmd(i int) string {
	switch o.kind {
	case "timer":
		k := st("jobs-bak", "/"+o.unit+".state")
		return fmt.Sprintf(`%s; [ "$(cat %s)" != enabled ] || old_root %s || { warn %s; echo %s >>"$STATE/manual-disable"; }`,
			keepOnce(k, "old_root "+q(`s=$(systemctl is-enabled `+q(o.unit)+` 2>/dev/null); echo "${s:-unknown}"`)), k, q("systemctl disable --now "+q(o.unit)),
			q("could not disable "+o.unit+" on the old server: disable it by hand"), q("systemd timer "+o.unit))
	case "chmod":
		m := st("jobs-bak", "/"+key(o.file)+".mode")
		return fmt.Sprintf(`%s; old_root %s`, keepOnce(m, "old_root "+q("stat -c %a "+q(o.file))), q("chmod a-x "+q(o.file)))
	}
	bak := st("jobs-bak", "/"+key(o.file))
	awk := `want="$HOPOVER_WANT" awk -v n=` + strconv.Itoa(o.line) + ` 'NR==n{ if ($0 ~ /^#hopover-disabled# /) {print; next} if (index($0, ENVIRON["want"])==0) bad=1; print "#hopover-disabled# " $0; next } {print} END{exit bad}'`
	remote := fmt.Sprintf(`HOPOVER_WANT=%s; export HOPOVER_WANT; t=$(mktemp) && %s %s >"$t" && cat "$t" >%s; rc=$?; rm -f "$t"; exit $rc`, q(o.cmd), awk, q(o.file), q(o.file))
	return fmt.Sprintf(`%s; old_root %s || { warn %s; echo %s >>"$STATE/manual-disable"; }`,
		keepOnce(bak, "old_root "+q("cat "+q(o.file))), q(remote),
		q(fmt.Sprintf("could not disable line %d of %s (it changed since the scan): disable it by hand", o.line, o.file)),
		q(fmt.Sprintf("line %d of %s", o.line, o.file)))
}

// restoreCmd puts the original back and then forgets the saved copy, so a later
// cutover saves a fresh one (the file may have been edited in between).
func (o jobOp) restoreCmd(i int) string {
	switch o.kind {
	case "timer":
		k := st("jobs-bak", "/"+o.unit+".state")
		return fmt.Sprintf(`if [ -f %s ]; then if [ "$(cat %s)" = enabled ]; then if old_root %s; then rm -f %s; else warn %s; bad=1; fi; else rm -f %s; fi; fi`, k, k, q("systemctl enable --now "+q(o.unit)), k, notBack(o.unit), k)
	case "chmod":
		m := st("jobs-bak", "/"+key(o.file)+".mode")
		return fmt.Sprintf(`if [ -f %s ]; then if old_root "chmod $(cat %s) "%s; then rm -f %s; else warn %s; bad=1; fi; fi`, m, m, q(q(o.file)), m, notBack(o.file))
	}
	bak := st("jobs-bak", "/"+key(o.file))
	return fmt.Sprintf(`if [ -f %s ]; then if old_root %s <%s; then rm -f %s; else warn %s; bad=1; fi; fi`, bak, q("cat >"+q(o.file)), bak, bak, notBack(o.file))
}

func notBack(what string) string { return q("could not enable " + what + " on the old server again") }
