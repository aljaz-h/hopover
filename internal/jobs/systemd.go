package jobs

import (
	"path"
	"strings"

	"github.com/aljaz-h/hopover/internal/redact"
	"github.com/aljaz-h/hopover/internal/report"
)

var stockTimerPrefix = []string{"apt-", "dpkg-db-backup", "e2scrub", "fstrim", "logrotate", "man-db", "motd-news",
	"systemd-", "ua-timer", "update-notifier", "fwupd", "apport", "phpsessionclean", "sysstat-", "mdcheck", "mdmonitor",
	"snapd.", "plocate", "lvm2", "cloud-", "unattended", "anacron", "fstrim"}

// ParseUnit parses a systemd unit file into "Section.Key" -> values.
func ParseUnit(text string) map[string][]string {
	out := map[string][]string{}
	sec := ""
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || l[0] == '#' || l[0] == ';' {
			continue
		}
		if l[0] == '[' && strings.HasSuffix(l, "]") {
			sec = l[1 : len(l)-1]
			continue
		}
		if k, v, ok := strings.Cut(l, "="); ok {
			key := sec + "." + strings.TrimSpace(k)
			if strings.TrimSpace(v) == "" { // empty assignment resets the list
				out[key] = nil
				continue
			}
			out[key] = append(out[key], strings.TrimSpace(v))
		}
	}
	return out
}

func stockTimer(name string) bool {
	for _, p := range stockTimerPrefix {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func (c *collector) timers() {
	type loc struct{ dir, owner, wants string }
	locs := []loc{
		{"/etc/systemd/system", "", "/etc/systemd/system/timers.target.wants"},
		{"/usr/local/lib/systemd/system", "", "/etc/systemd/system/timers.target.wants"},
		{"/lib/systemd/system", "", "/etc/systemd/system/timers.target.wants"},
		{"/usr/lib/systemd/system", "", "/etc/systemd/system/timers.target.wants"},
	}
	for user, home := range c.homes {
		if home == "/root" || strings.HasPrefix(home, "/home/") {
			d := path.Join(home, ".config/systemd/user")
			locs = append(locs, loc{d, user, d + "/timers.target.wants"})
		}
	}
	seen := map[string]bool{}
	for _, l := range locs {
		ents, err := c.env.FS.ReadDir(l.dir, 2000)
		if err != nil {
			c.env.FileErr("systemd", l.dir, err)
			continue
		}
		for _, e := range ents {
			if !strings.HasSuffix(e.Name, ".timer") || !e.IsRegular() {
				continue
			}
			key := l.owner + "|" + e.Name
			if seen[key] {
				continue // earlier directories take precedence
			}
			seen[key] = true
			_, werr := c.env.FS.Lstat(path.Join(l.wants, e.Name))
			enabled := werr == nil
			packaged := strings.HasPrefix(l.dir, "/lib") || strings.HasPrefix(l.dir, "/usr/lib")
			base := strings.TrimSuffix(e.Name, ".timer")
			if packaged && (!enabled || stockTimer(base)) {
				if enabled {
					c.env.StockSkip++
				}
				continue
			}
			b, err := c.env.FS.ReadFile(e.Path, 1<<20)
			if err != nil {
				c.env.FileErr("systemd", e.Path, err)
				continue
			}
			tu := ParseUnit(string(b))
			var sched []string
			for _, k := range []string{"OnCalendar", "OnBootSec", "OnStartupSec", "OnUnitActiveSec", "OnUnitInactiveSec", "OnActiveSec"} {
				for _, v := range tu["Timer."+k] {
					sched = append(sched, k+"="+v)
				}
			}
			unit := base + ".service"
			if u := tu["Timer.Unit"]; len(u) > 0 {
				unit = u[0]
			}
			cmd, owner, envKeys, creds, secrets, wd := c.service(unit, l.dir, l.owner)
			id := "job:systemd:" + e.Name
			if l.owner != "" {
				id = "job:systemd-user:" + l.owner + ":" + e.Name
			}
			j := c.build(id, "systemd-timer", owner, strings.Join(sched, "; "), e.Path, cmd, enabled)
			j.EnvKeys, j.SecretRefs = envKeys, append(j.SecretRefs, secrets...)
			j.Credentials = mergeCreds(j.Credentials, creds)
			_ = wd
			if packaged {
				j.Package = "(system package)"
			}
			if cmd == "" {
				j.Missing = append(j.Missing, "service unit "+unit)
			}
			c.jobs = append(c.jobs, j)
		}
	}
}

// service reads the service a timer triggers.
func (c *collector) service(unit, timerDir, userOwner string) (cmd, owner string, envKeys []string, creds []report.CredFile, secrets []report.SecretRef, wd string) {
	dirs := []string{timerDir, "/etc/systemd/system", "/usr/local/lib/systemd/system", "/lib/systemd/system", "/usr/lib/systemd/system"}
	var text []byte
	var src string
	for _, d := range dirs {
		if b, err := c.env.FS.ReadFile(path.Join(d, unit), 1<<20); err == nil {
			text, src = b, path.Join(d, unit)
			break
		}
	}
	if text == nil {
		return "", "root", nil, nil, nil, ""
	}
	su := ParseUnit(string(text))
	owner = "root"
	if u := su["Service.User"]; len(u) > 0 {
		owner = u[0]
	}
	if userOwner != "" {
		owner = userOwner
	}
	var cmds []string
	for _, k := range []string{"Service.ExecStartPre", "Service.ExecStart"} {
		for _, v := range su[k] {
			cmds = append(cmds, strings.TrimLeft(v, "@-:+!"))
		}
	}
	cmd = strings.Join(cmds, " ; ")
	if w := su["Service.WorkingDirectory"]; len(w) > 0 {
		wd = w[0]
	}
	for _, ev := range su["Service.Environment"] {
		for _, kv := range strings.Fields(ev) {
			k, v, ok := strings.Cut(strings.Trim(kv, `"'`), "=")
			if !ok {
				continue
			}
			envKeys = append(envKeys, k)
			if redact.SensitiveKey(k) && v != "" {
				secrets = append(secrets, report.SecretRef{Name: k, Where: src, Inline: true})
				c.env.Warn("secrets", src, "systemd unit sets "+k+" inline; the value is not recorded")
			}
		}
	}
	for _, ef := range su["Service.EnvironmentFile"] {
		p := strings.TrimPrefix(ef, "-")
		if path.IsAbs(p) {
			cf := report.CredFile{Path: path.Clean(p), Kind: "env-file"}
			if fi, err := c.env.FS.Lstat(p); err == nil {
				cf.Exists = true
				cf.Mode = modeStr(fi.Mode.Perm())
			}
			creds = append(creds, cf)
		}
	}
	return
}
