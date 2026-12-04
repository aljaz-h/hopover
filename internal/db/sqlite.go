package db

import (
	"path"
	"sort"
	"strings"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/inventory"
	"github.com/aljaz-h/hopover/internal/report"
)

// SQLite turns the header-verified files found by the inventory into
// report entries with their -wal/-shm/-journal companions and owner.
func SQLite(env *collect.Env, units []Unit, inv *inventory.Found) []report.SQLite {
	out := []report.SQLite{}
	for _, p := range inventory.SortedKeys(inv.SQLite) {
		h := inv.SQLite[p]
		s := report.SQLite{ID: "sqlite:" + p, Path: p, SizeBytes: h.Size, PageSize: h.PageSize, WALMode: h.WAL,
			Related: []report.SQLiteExtra{}, Migration: "copy-after-stop"}
		walPending := false
		for _, kind := range []string{"wal", "shm", "journal"} {
			rp := p + "-" + kind
			if fi, err := env.FS.Lstat(rp); err == nil && fi.IsRegular() {
				s.Related = append(s.Related, report.SQLiteExtra{Path: rp, Kind: kind, SizeBytes: fi.Size})
				if kind != "shm" && fi.Size > 0 {
					walPending = true
				}
			}
		}
		if o, u := owner(p, units); o != nil {
			s.Owner, s.AppRunning = o, u.Running
			if u.Running {
				s.Notes = append(s.Notes, "Used by a running container ("+u.Label()+"): stop it before copying, or the copy can be inconsistent.")
			}
		} else {
			s.Notes = append(s.Notes, "No container mounts this path: it belongs to a host application, or is unused.")
		}
		if walPending {
			s.Notes = append(s.Notes, "A non-empty -wal or -journal file exists: copy the database together with its -wal, -shm and -journal files after stopping the app.")
		} else if h.WAL {
			s.Notes = append(s.Notes, "Database is in WAL mode: copy the -wal and -shm files too if they appear.")
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func owner(p string, units []Unit) (*report.SQLiteOwner, Unit) {
	best, bestLen := (*report.SQLiteOwner)(nil), -1
	var bu Unit
	for _, u := range units {
		for _, m := range u.Mounts {
			if m.Source == "" || m.Type == "tmpfs" {
				continue
			}
			if (p == m.Source || strings.HasPrefix(p, strings.TrimSuffix(m.Source, "/")+"/")) && len(m.Source) > bestLen {
				rel := strings.TrimPrefix(p, m.Source)
				best = &report.SQLiteOwner{Project: u.Project, Service: u.Service, Container: u.Container,
					ContainerPath: path.Join(m.Target, rel)}
				bestLen, bu = len(m.Source), u
			}
		}
	}
	return best, bu
}
