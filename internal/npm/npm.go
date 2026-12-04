// Package npm detects Nginx Proxy Manager installs (the jc21 image layout):
// data folder, Let's Encrypt folder and database, and the exact version.
package npm

import (
	"context"
	"path"
	"regexp"
	"strings"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/db"
	"github.com/aljaz-h/hopover/internal/report"
)

var reNPM = regexp.MustCompile(`(^|/)nginx-proxy-manager(-[a-z]+)?(:|@|$)`)
var reNumeric = regexp.MustCompile(`^v?\d+\.\d+(\.\d+)?`)

func Detect(ctx context.Context, env *collect.Env, units []db.Unit) []report.NPMInstance {
	out := []report.NPMInstance{}
	for _, u := range units {
		if !reNPM.MatchString(u.Image.Ref) {
			continue
		}
		n := report.NPMInstance{ID: "npm:" + u.Label(), Project: u.Project, Service: u.Service, Container: u.Container,
			Running: u.Running, Image: u.Image, DBType: "unknown"}
		for _, m := range u.Mounts {
			switch m.Target {
			case "/data":
				n.DataPath, n.DataSize = m.Source, m.SizeBytes
				n.SizesKnown = m.SizeKnown
			case "/etc/letsencrypt":
				n.LetsEncrypt, n.LESize = m.Source, m.SizeBytes
			}
		}
		switch v := u.VersionEnv["NPM_BUILD_VERSION"]; {
		case v != "":
			n.Version, n.VersionSource = v, "NPM_BUILD_VERSION in the container"
		case u.Image.Version != "":
			n.Version, n.VersionSource = u.Image.Version, "image label"
		case reNumeric.MatchString(db.Tag(u.Image.Ref)):
			n.Version, n.VersionSource = db.Tag(u.Image.Ref), "image tag"
		default:
			n.Notes = append(n.Notes, "Version number could not be determined. Keep the exact image shown above (ID/digest) on the new server.")
		}
		for _, k := range u.EnvKeys {
			if k == "DB_MYSQL_HOST" {
				n.DBType = "mysql"
				n.Notes = append(n.Notes, "Uses MySQL/MariaDB (DB_MYSQL_* variables): migrate that database as well; its container is likely one of: "+strings.Join(u.DependsOn, ", "))
			}
			if k == "DB_SQLITE_FILE" {
				n.Notes = append(n.Notes, "DB_SQLITE_FILE is set: the SQLite file may not be at the default location.")
			}
		}
		if n.DataPath != "" {
			dbp := path.Join(n.DataPath, "database.sqlite")
			if fi, err := env.FS.Lstat(dbp); err == nil && fi.IsRegular() {
				if n.DBType == "unknown" {
					n.DBType = "sqlite"
				}
				n.DBPath = dbp
				for _, k := range []string{"wal", "shm", "journal"} {
					if rf, err := env.FS.Lstat(dbp + "-" + k); err == nil && rf.IsRegular() {
						n.DBRelated = append(n.DBRelated, report.SQLiteExtra{Path: dbp + "-" + k, Kind: k, SizeBytes: rf.Size})
					}
				}
			}
			if ents, err := env.FS.ReadDir(path.Join(n.DataPath, "nginx/proxy_host"), 5000); err == nil {
				for _, e := range ents {
					if strings.HasSuffix(e.Name, ".conf") {
						n.ProxyHostFiles++
					}
				}
			}
		} else {
			n.Notes = append(n.Notes, "No /data mount found: the NPM data folder could not be located.")
		}
		if n.LetsEncrypt != "" {
			if ents, err := env.FS.ReadDir(path.Join(n.LetsEncrypt, "live"), 5000); err == nil {
				for _, e := range ents {
					if e.IsDir() {
						n.Certificates++
					}
				}
			}
		} else {
			n.Notes = append(n.Notes, "No /etc/letsencrypt mount found: certificates may live inside the data folder or be missing.")
		}
		for _, p := range u.Ports {
			if strings.Contains(p, ":81/") || strings.HasSuffix(p, ":81") {
				n.AdminPort = p
			}
		}
		n.Notes = append(n.Notes,
			"Keep the same NPM version on the new server; apply configuration changes afterwards through its API (later milestone).",
			"Copy the data and Let's Encrypt folders with ownership and permissions intact, after stopping the container (SQLite).")
		out = append(out, n)
	}
	return out
}
