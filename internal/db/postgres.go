package db

import (
	"context"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/host"
	"github.com/aljaz-h/hopover/internal/report"
)

var (
	pgImages  = map[string]bool{"postgres": true, "postgresql": true, "postgis": true, "timescaledb": true, "timescaledb-ha": true, "pgvector": true, "pgautoupgrade": true, "pgvecto-rs": true, "citus": true}
	rePGData  = regexp.MustCompile(`^(/var/lib/postgresql(/data|/\d+/docker)?|/bitnami/postgresql(/data)?)$`)
	reMajor   = regexp.MustCompile(`^(\d+)(?:[.-]|$)`)
	rePGVer   = regexp.MustCompile(`^\d+(\.\d+)?$`)
	reConfDir = regexp.MustCompile(`^data_directory\s*=\s*'([^']*)'`)
	reConfPrt = regexp.MustCompile(`^port\s*=\s*(\d+)`)
)

const dumpNote = "Migrate with pg_dumpall (roles and databases) or per-database pg_dump and restore; the new server needs the same or a newer major version. Never copy the data directory of a running server."

// Postgres finds containerised and host PostgreSQL servers.
func Postgres(ctx context.Context, env *collect.Env, units []Unit) []report.Postgres {
	out := []report.Postgres{}
	for _, u := range units {
		var data *report.Mount
		for i := range u.Mounts {
			if rePGData.MatchString(u.Mounts[i].Target) {
				data = &u.Mounts[i]
				break
			}
		}
		if !pgImages[ImageBase(u.Image.Ref)] && !strings.Contains(u.Image.Ref, "supabase/postgres") && data == nil {
			continue
		}
		p := report.Postgres{ID: "postgres:" + u.Label(), Location: "container", Project: u.Project, Service: u.Service,
			Container: u.Container, Image: u.Image.Ref, Running: u.Running, SecretKeys: u.SecretKeys, Migration: "dump-restore",
			Notes: []string{dumpNote}}
		if data != nil {
			p.DataPath = data.Source
			p.SizeBytes, p.SizeKnown = data.SizeBytes, data.SizeKnown
			if data.Source != "" {
				if v, ok := pgVersionFile(env, data.Source); ok {
					p.Version, p.VersionSource = v, "PG_VERSION file in the data directory"
				}
			}
		} else {
			p.Notes = append(p.Notes, "No data mount found at the usual PostgreSQL paths; locate the data directory manually.")
		}
		if p.Version == "" {
			if v := u.VersionEnv["PG_VERSION"]; v != "" {
				p.Version, p.VersionSource = v, "container PG_VERSION variable"
			} else if m := reMajor.FindStringSubmatch(Tag(u.Image.Ref)); m != nil && (pgImages[ImageBase(u.Image.Ref)] || strings.Contains(u.Image.Ref, "supabase/postgres")) {
				p.Version, p.VersionSource = m[1], "image tag (major version only)"
			} else {
				p.Notes = append(p.Notes, "Version could not be determined (data directory unreadable and the image tag has no version); check it before choosing the target version.")
			}
		}
		p.Dependents = dependents(units, u)
		if !u.Running {
			p.Notes = append(p.Notes, "Container is stopped: start it (or restore from backup) to dump it.")
		}
		out = append(out, p)
	}
	out = append(out, hostClusters(ctx, env)...)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func dependents(units []Unit, db Unit) []string {
	var out []string
	for _, u := range units {
		if u.Project != "" && u.Project == db.Project {
			for _, d := range u.DependsOn {
				if d == db.Service {
					out = append(out, u.Label())
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// pgVersionFile looks for PG_VERSION in a data directory (also one or two
// levels down, for the PostgreSQL 18+ image layout).
func pgVersionFile(env *collect.Env, dir string) (string, bool) {
	var found string
	_, err := env.FS.Walk(dir, host.WalkOpts{MaxDepth: 3, MaxEntries: 2000}, func(i host.FileInfo, depth int) host.Action {
		if found != "" {
			return host.Stop
		}
		if i.IsRegular() && i.Name == "PG_VERSION" {
			if b, err := env.FS.ReadFile(i.Path, 64); err == nil && rePGVer.MatchString(strings.TrimSpace(string(b))) {
				found = strings.TrimSpace(string(b))
				return host.Stop
			}
		}
		if i.IsDir() && (i.Name == "base" || i.Name == "pg_wal") {
			return host.SkipDir // large; never contains PG_VERSION
		}
		return host.Continue
	})
	if err != nil {
		env.FileErr("postgres", dir, err)
	}
	return found, found != ""
}

func hostClusters(ctx context.Context, env *collect.Env) []report.Postgres {
	var out []report.Postgres
	vers, err := env.FS.ReadDir("/etc/postgresql", 50)
	if err != nil {
		env.FileErr("postgres", "/etc/postgresql", err)
		return nil
	}
	for _, v := range vers {
		if !v.IsDir() {
			continue
		}
		clusters, _ := env.FS.ReadDir(v.Path, 50)
		for _, c := range clusters {
			conf, err := env.FS.ReadFile(path.Join(c.Path, "postgresql.conf"), 1<<20)
			if err != nil {
				env.FileErr("postgres", c.Path, err)
				continue
			}
			data := path.Join("/var/lib/postgresql", v.Name, c.Name)
			port := 5432
			for _, l := range strings.Split(string(conf), "\n") {
				l = strings.TrimSpace(l)
				if m := reConfDir.FindStringSubmatch(l); m != nil {
					data = m[1]
				}
				if m := reConfPrt.FindStringSubmatch(l); m != nil {
					port, _ = strconv.Atoi(m[1])
				}
			}
			p := report.Postgres{ID: "postgres:host:" + v.Name + "/" + c.Name, Location: "host", Version: v.Name,
				VersionSource: "cluster directory name", Cluster: v.Name + "/" + c.Name, DataPath: data, Port: port,
				Migration: "dump-restore", Notes: []string{dumpNote, "Installed on the host (not in Docker): the new server needs the postgresql package of the same or a newer major version."}}
			_, perr := env.FS.Lstat(path.Join(data, "postmaster.pid"))
			p.Running = perr == nil
			p.SizeBytes, p.SizeKnown = env.Size(ctx, data)
			out = append(out, p)
		}
	}
	return out
}
