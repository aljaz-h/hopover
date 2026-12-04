// Package db detects PostgreSQL servers and SQLite databases. It never
// connects to a database: it reads versions and sizes from files and from
// the container model.
package db

import (
	"strings"

	"github.com/aljaz-h/hopover/internal/report"
)

// Unit is a service or standalone container, flattened.
type Unit struct {
	Project, Service, Container string
	Running                     bool
	Image                       report.Image
	Mounts                      []report.Mount
	EnvKeys, SecretKeys, Ports  []string
	DependsOn                   []string
	VersionEnv                  map[string]string
}

func (u Unit) Label() string {
	if u.Project != "" {
		return u.Project + "/" + u.Service
	}
	return "container/" + u.Container
}

func Units(projects []report.ComposeProject, unmanaged []report.UnmanagedContainer) []Unit {
	var out []Unit
	for _, p := range projects {
		for _, s := range p.Services {
			u := Unit{Project: p.Name, Service: s.Name, Image: s.Image, Mounts: s.Mounts, EnvKeys: s.EnvKeys,
				SecretKeys: s.SecretKeys, Ports: s.Ports, DependsOn: s.DependsOn, VersionEnv: s.VersionEnv}
			for _, c := range s.Containers {
				if u.Container == "" {
					u.Container = c.Name
				}
				u.Running = u.Running || c.State == "running"
			}
			out = append(out, u)
		}
	}
	for _, c := range unmanaged {
		out = append(out, Unit{Container: c.Name, Running: c.State == "running", Image: c.Image, Mounts: c.Mounts,
			EnvKeys: c.EnvKeys, SecretKeys: c.SecretKeys, Ports: c.Ports, VersionEnv: c.VersionEnv})
	}
	return out
}

// ImageBase returns the last path segment of an image reference, without
// registry, tag or digest: "localhost:5000/team/postgis:15" -> "postgis".
func ImageBase(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	seg := ref[strings.LastIndex(ref, "/")+1:]
	seg, _, _ = strings.Cut(seg, ":")
	return seg
}

// Tag returns the tag of a reference, or "".
func Tag(ref string) string {
	last := ref[strings.LastIndex(ref, "/")+1:]
	if i := strings.Index(last, "@"); i >= 0 {
		last = last[:i]
	}
	if i := strings.LastIndex(last, ":"); i >= 0 {
		return last[i+1:]
	}
	return ""
}
