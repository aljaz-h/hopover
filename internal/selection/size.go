package selection

import (
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/aljaz-h/hopover/internal/report"
)

// Sizes are computed without counting the same bytes twice: a SQLite file or
// an NPM folder inside a bind mount that is already counted adds nothing, and
// a PostgreSQL data folder is replaced by the size of its dump (it is never
// copied raw).

type bindSrc struct {
	path  string
	size  int64
	known bool
}

// pgExcluded returns the volume ids and bind paths holding PostgreSQL data
// folders. They are restored from a dump, not copied.
func (x *Index) pgExcluded() (vols map[string]bool, binds []string) {
	vols = map[string]bool{}
	for _, pg := range x.R.Databases.Postgres {
		pr := x.projects[pg.Project]
		if pr == nil {
			continue
		}
		for _, s := range pr.Services {
			if s.Name != pg.Service {
				continue
			}
			for _, m := range s.Mounts {
				if !isPGData(m.Target, pg.DataPath) {
					continue
				}
				switch m.Type {
				case "volume":
					vols["volume:"+m.Volume] = true
				case "bind":
					binds = append(binds, m.Source)
				}
			}
		}
	}
	return vols, binds
}

func isPGData(target, data string) bool {
	if data != "" && (target == data || strings.HasPrefix(data, target+"/")) {
		return true
	}
	return target == "/var/lib/postgresql/data" || target == "/var/lib/postgresql" || target == "/bitnami/postgresql"
}

func under(p, dir string) bool {
	p, dir = path.Clean(p), path.Clean(dir)
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

// dedupeBinds sorts and drops paths nested inside another path in the list.
func dedupeBinds(all []bindSrc) []bindSrc {
	sort.Slice(all, func(i, j int) bool { return all[i].path < all[j].path })
	var out []bindSrc
	for _, b := range all {
		nested := false
		for _, o := range out {
			if under(b.path, o.path) {
				nested = true
			}
		}
		if !nested {
			out = append(out, b)
		}
	}
	return out
}

// projectBinds lists the existing bind-mount sources of a project, without
// duplicates or nested paths, minus excluded ones.
func projectBinds(p *report.ComposeProject, skip []string) []bindSrc {
	seen := map[string]bindSrc{}
	for _, s := range p.Services {
		for _, m := range s.Mounts {
			if m.Type != "bind" || !m.Exists || m.Source == "" {
				continue
			}
			ex := false
			for _, d := range skip {
				if under(m.Source, d) {
					ex = true
				}
			}
			if !ex {
				seen[m.Source] = bindSrc{m.Source, m.SizeBytes, m.SizeKnown}
			}
		}
	}
	var all []bindSrc
	for _, b := range seen {
		all = append(all, b)
	}
	return dedupeBinds(all)
}

// fillProjects sets the size and summary of every project item.
func (x *Index) fillProjects() {
	exV, exB := x.pgExcluded()
	for i := range x.Items {
		it := &x.Items[i]
		p := x.projects[it.Name]
		if it.Group != GroupProject || p == nil {
			continue
		}
		var sz int64
		known := true
		for _, vid := range p.Volumes {
			if v := x.volumes[vid]; v != nil && !exV[vid] {
				sz += v.SizeBytes
				known = known && v.SizeKnown
			}
		}
		for _, b := range projectBinds(p, exB) {
			sz += b.size
			known = known && b.known
		}
		parts := []string{plural(len(p.Services), "service")}
		for _, pg := range x.R.Databases.Postgres {
			if pg.Project == p.Name {
				sz += pg.SizeBytes
				known = known && pg.SizeKnown
				parts = append(parts, "PostgreSQL")
				break
			}
		}
		for _, s := range x.R.Databases.SQLite {
			if s.Owner != nil && s.Owner.Project == p.Name {
				parts = append(parts, "SQLite")
				break
			}
		}
		for _, n := range x.R.NginxProxyManager {
			if n.Project == p.Name {
				parts = append(parts, "Nginx Proxy Manager")
				break
			}
		}
		it.SizeBytes, it.SizeKnown = sz, known
		it.Summary = strings.Join(parts, " · ")
	}
}

func plural(n int, w string) string {
	if n == 1 {
		return "1 " + w
	}
	return strconv.Itoa(n) + " " + w + "s"
}

// total sums what would be copied for the selection without double counting.
func (x *Index) total(sel map[string]bool) (bytes int64, unknown int) {
	exV, exB := x.pgExcluded()
	var counted []string
	add := func(sz int64, known bool) {
		bytes += sz
		if !known {
			unknown++
		}
	}
	for i := range x.R.Volumes {
		v := &x.R.Volumes[i]
		if sel[v.ID] && !exV[v.ID] {
			add(v.SizeBytes, v.SizeKnown)
			counted = append(counted, v.Mountpoint)
		}
	}
	var binds []bindSrc
	for i := range x.R.ComposeProjects {
		p := &x.R.ComposeProjects[i]
		if sel[p.ID] {
			binds = append(binds, projectBinds(p, exB)...)
		}
	}
	for _, b := range dedupeBinds(binds) {
		dup := false
		for _, c := range counted {
			if c != "" && under(b.path, c) {
				dup = true
			}
		}
		if !dup {
			add(b.size, b.known)
			counted = append(counted, b.path)
		}
	}
	covered := func(p string) bool {
		for _, c := range counted {
			if c != "" && p != "" && under(p, c) {
				return true
			}
		}
		return false
	}
	for _, pg := range x.R.Databases.Postgres {
		if sel[pg.ID] {
			add(pg.SizeBytes, pg.SizeKnown)
		}
	}
	for _, s := range x.R.Databases.SQLite {
		if sel[s.ID] && !covered(s.Path) {
			sz := s.SizeBytes
			for _, e := range s.Related {
				sz += e.SizeBytes
			}
			add(sz, true)
		}
	}
	for _, n := range x.R.NginxProxyManager {
		if sel[n.ID] && !(covered(n.DataPath) && covered(n.LetsEncrypt)) {
			add(n.DataSize+n.LESize, n.SizesKnown)
		}
	}
	return bytes, unknown
}

// Reconcile maps an earlier choice onto this index. Ids that still exist keep
// their state; ids that were not known before are new and start unselected.
func (x *Index) Reconcile(prevSel, prevKnown []string) (sel, newIDs []string) {
	known := map[string]bool{}
	for _, id := range prevKnown {
		known[id] = true
	}
	for _, id := range prevSel {
		if x.Has(id) {
			sel = append(sel, id)
		}
	}
	for _, it := range x.Items {
		if !known[it.ID] {
			newIDs = append(newIDs, it.ID)
		}
	}
	return sel, newIDs
}
