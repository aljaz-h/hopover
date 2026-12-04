package selection

import (
	"testing"

	"github.com/aljaz-h/hopover/internal/report"
)

func sizeIndex() *Index {
	r := &report.Report{
		ComposeProjects: []report.ComposeProject{{ID: "project:a", Name: "a", Volumes: []string{"volume:a_pg", "volume:a_data"},
			Services: []report.Service{
				{Name: "db", Mounts: []report.Mount{{Type: "volume", Volume: "a_pg", Target: "/var/lib/postgresql/data"}}},
				{Name: "web", Mounts: []report.Mount{
					{Type: "bind", Source: "/srv/a", Target: "/app", Exists: true, SizeBytes: 100, SizeKnown: true},
					{Type: "bind", Source: "/srv/a/uploads", Target: "/up", Exists: true, SizeBytes: 40, SizeKnown: true},
					{Type: "volume", Volume: "a_data", Target: "/data"}}}}}},
		Volumes: []report.Volume{
			{ID: "volume:a_pg", Name: "a_pg", Mountpoint: "/var/lib/docker/volumes/a_pg/_data", SizeBytes: 5000, SizeKnown: true},
			{ID: "volume:a_data", Name: "a_data", Mountpoint: "/var/lib/docker/volumes/a_data/_data", SizeBytes: 300, SizeKnown: true}},
		Databases: report.Databases{
			Postgres: []report.Postgres{{ID: "postgres:a/db", Project: "a", Service: "db", SizeBytes: 700, SizeKnown: true}},
			SQLite: []report.SQLite{
				{ID: "sqlite:/srv/a/x.db", Path: "/srv/a/x.db", SizeBytes: 10},
				{ID: "sqlite:/other/y.db", Path: "/other/y.db", SizeBytes: 20, Related: []report.SQLiteExtra{{SizeBytes: 5}}}}},
	}
	return Build(r)
}

func TestTotalDoesNotDoubleCount(t *testing.T) {
	x := sizeIndex()
	all := []string{"project:a", "volume:a_pg", "volume:a_data", "postgres:a/db", "sqlite:/srv/a/x.db", "sqlite:/other/y.db"}
	res := x.Evaluate(all)
	// /srv/a (100, uploads nested inside it) + a_data 300 + dump 700 + y.db 25.
	// Not counted: Postgres data volume (5000) and x.db (inside /srv/a).
	if res.TotalBytes != 100+300+700+25 {
		t.Errorf("total = %d", res.TotalBytes)
	}
	var proj Item
	for _, it := range x.Items {
		if it.ID == "project:a" {
			proj = it
		}
	}
	if proj.SizeBytes != 100+300+700 || !proj.SizeKnown {
		t.Errorf("project size = %d known=%v", proj.SizeBytes, proj.SizeKnown)
	}
	if proj.Summary != "2 services · PostgreSQL" {
		t.Errorf("summary %q", proj.Summary)
	}
}

func TestTotalCountsOnlyWhatIsSelected(t *testing.T) {
	x := sizeIndex()
	if got := x.Evaluate([]string{"volume:a_data"}).TotalBytes; got != 300 {
		t.Errorf("volume alone = %d", got)
	}
	if got := x.Evaluate(nil).TotalBytes; got != 0 {
		t.Errorf("nothing selected = %d", got)
	}
}

func TestReconcile(t *testing.T) {
	x := sizeIndex()
	sel, nw := x.Reconcile([]string{"project:a", "project:gone"}, []string{"project:a", "volume:a_pg", "project:gone"})
	if len(sel) != 1 || sel[0] != "project:a" {
		t.Errorf("sel %v", sel)
	}
	want := map[string]bool{"volume:a_data": true, "postgres:a/db": true, "sqlite:/srv/a/x.db": true, "sqlite:/other/y.db": true}
	if len(nw) != len(want) {
		t.Errorf("new %v", nw)
	}
	for _, id := range nw {
		if !want[id] {
			t.Errorf("unexpected new %s", id)
		}
	}
}
