package db

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/host"
	"github.com/aljaz-h/hopover/internal/report"
)

func env(t *testing.T) (*collect.Env, string) {
	t.Helper()
	f, err := host.NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return collect.New(f, host.DeniedRunner{}, collect.DefaultOptions(), nil), f.Root()
}

func put(t *testing.T, root, p, c string) {
	t.Helper()
	full := filepath.Join(root, p)
	os.MkdirAll(filepath.Dir(full), 0o755)
	if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestImageBaseAndTag(t *testing.T) {
	cases := []struct{ ref, base, tag string }{
		{"postgres:16", "postgres", "16"},
		{"docker.io/library/postgres:16-alpine", "postgres", "16-alpine"},
		{"localhost:5000/team/postgis:15", "postgis", "15"},
		{"postgres@sha256:" + strings.Repeat("a", 64), "postgres", ""},
		{"ghcr.io/x/y:1.2@sha256:" + strings.Repeat("a", 64), "y", "1.2"},
		{"redis", "redis", ""},
	}
	for _, c := range cases {
		if b, tag := ImageBase(c.ref), Tag(c.ref); b != c.base || tag != c.tag {
			t.Errorf("%s: base=%q tag=%q, want %q %q", c.ref, b, tag, c.base, c.tag)
		}
	}
}

func TestPostgresContainerVersionSources(t *testing.T) {
	e, root := env(t)
	put(t, root, "data/pg1/PG_VERSION", "15\n")
	put(t, root, "data/pg18/18/docker/PG_VERSION", "18\n") // layout of the PostgreSQL 18 image
	mk := func(name, ref, src string, running bool) Unit {
		return Unit{Project: "p", Service: name, Container: name, Running: running, Image: report.Image{Ref: ref},
			Mounts: []report.Mount{{Type: "bind", Source: src, Target: "/var/lib/postgresql/data", SizeBytes: 5, SizeKnown: true}}}
	}
	units := []Unit{
		mk("file", "postgres:latest", "/data/pg1", true),
		mk("pg18", "postgres:18", "/data/pg18", true),
		mk("tagonly", "postgis/postgis:16-3.4", "/data/unreadable", false),
		{Project: "p", Service: "web", DependsOn: []string{"file"}, Image: report.Image{Ref: "web:1"}},
		{Project: "p", Service: "exporter", Image: report.Image{Ref: "prometheuscommunity/postgres-exporter:v0.15"}},
		{Project: "p", Service: "custom", Image: report.Image{Ref: "myorg/mydb:1"}, Mounts: []report.Mount{{Type: "volume", Source: "/v", Target: "/var/lib/postgresql/data"}}},
	}
	got := Postgres(context.Background(), e, units)
	by := map[string]report.Postgres{}
	for _, p := range got {
		by[p.Service] = p
	}
	if len(by) != 4 {
		t.Fatalf("expected file, pg18, tagonly and custom (mount-based) but not the exporter: %+v", by)
	}
	if p := by["file"]; p.Version != "15" || !strings.Contains(p.VersionSource, "PG_VERSION file") || strings.Join(p.Dependents, ",") != "p/web" || !p.Running || p.SizeBytes != 5 || p.Migration != "dump-restore" {
		t.Errorf("file = %+v", p)
	}
	if by["pg18"].Version != "18" {
		t.Errorf("pg18 = %+v", by["pg18"])
	}
	if p := by["tagonly"]; p.Version != "16" || !strings.Contains(p.VersionSource, "major version only") || p.Running {
		t.Errorf("tagonly = %+v", p)
	}
	if p := by["custom"]; p.Version != "" || !strings.Contains(strings.Join(p.Notes, " "), "Version could not be determined") {
		t.Errorf("custom = %+v", p)
	}
}

func TestPostgresHostClusters(t *testing.T) {
	e, root := env(t)
	put(t, root, "etc/postgresql/15/main/postgresql.conf", "# c\ndata_directory = '/var/lib/postgresql/15/main'\nport = 5433\nlisten_addresses = 'localhost'\n")
	put(t, root, "var/lib/postgresql/15/main/postmaster.pid", "123\n")
	put(t, root, "etc/postgresql/13/old/postgresql.conf", "port = 5432\n")
	got := hostClusters(context.Background(), e)
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	var main, old report.Postgres
	for _, p := range got {
		if p.Cluster == "15/main" {
			main = p
		} else {
			old = p
		}
	}
	if main.Version != "15" || main.Port != 5433 || !main.Running || main.DataPath != "/var/lib/postgresql/15/main" || main.Location != "host" {
		t.Errorf("main = %+v", main)
	}
	if old.Version != "13" || old.Running || old.DataPath != "/var/lib/postgresql/13/old" || old.Port != 5432 {
		t.Errorf("old (default data dir, not running) = %+v", old)
	}
}
