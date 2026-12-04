package jobs

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/redact"
	"github.com/aljaz-h/hopover/internal/report"
)

// Entry is one parsed crontab line.
type Entry struct {
	Line     int
	Schedule string
	User     string // only for system crontabs
	Command  string
}

var (
	reCronEnv   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\s*=`)
	reCronSpec  = regexp.MustCompile(`^(@(?:reboot|yearly|annually|monthly|weekly|daily|midnight|hourly))\s+(.*)$`)
	reCronField = regexp.MustCompile(`^(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(.*)$`)
	reRunName   = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	reStockCron = regexp.MustCompile(`run-parts\s+--report\s+/etc/cron\.|anacron`)
	reInterest  = regexp.MustCompile(`certbot|backup|restic|borg|rsnapshot|duplicity|bacula|postgresql`)
)

// ParseCrontab parses crontab text. With system=true each line has a user
// column. It returns the entries and the names (not values) of variables.
func ParseCrontab(text string, system bool) (entries []Entry, envNames []string) {
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if reCronEnv.MatchString(line) {
			k, _, _ := strings.Cut(line, "=")
			envNames = append(envNames, strings.TrimSpace(k))
			continue
		}
		var sched, rest string
		if m := reCronSpec.FindStringSubmatch(line); m != nil {
			sched, rest = m[1], m[2]
		} else if m := reCronField.FindStringSubmatch(line); m != nil {
			if !validSchedule(m[1:6]) {
				continue
			}
			sched, rest = strings.Join(m[1:6], " "), m[6]
		} else {
			continue
		}
		e := Entry{Line: i + 1, Schedule: sched}
		if system {
			rest = strings.TrimSpace(rest)
			i := strings.IndexAny(rest, " \t")
			if i < 0 {
				continue
			}
			e.User, rest = rest[:i], strings.TrimSpace(rest[i:])
		}
		e.Command = strings.TrimSpace(rest)
		entries = append(entries, e)
	}
	return entries, envNames
}

type collector struct {
	env         *collect.Env
	an          *Analyzer
	homes       map[string]string
	owned       map[string]string // path -> dpkg package, filled lazily
	loadedOwned bool
	jobs        []report.Job
}

// Collect finds cron jobs and systemd timers and analyses their scripts.
func Collect(ctx context.Context, env *collect.Env, an *Analyzer) []report.Job {
	c := &collector{env: env, an: an, homes: map[string]string{}}
	c.loadPasswd()
	c.cron()
	c.timers()
	sort.Slice(c.jobs, func(i, j int) bool { return c.jobs[i].ID < c.jobs[j].ID })
	if c.jobs == nil {
		c.jobs = []report.Job{}
	}
	return c.jobs
}

func (c *collector) loadPasswd() {
	b, err := c.env.FS.ReadFile("/etc/passwd", 1<<20)
	if err != nil {
		c.env.FileErr("jobs", "/etc/passwd", err)
		return
	}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Split(l, ":")
		if len(f) >= 6 {
			c.homes[f[0]] = f[5]
		}
	}
}

// ---- dpkg ownership (to drop stock jobs) ---------------------------------------

func (c *collector) pkgOf(p string) string {
	if !c.loadedOwned {
		c.loadedOwned = true
		c.owned = map[string]string{}
		ents, err := c.env.FS.ReadDir("/var/lib/dpkg/info", 50000)
		if err != nil {
			return ""
		}
		for _, e := range ents {
			if !strings.HasSuffix(e.Name, ".list") {
				continue
			}
			b, err := c.env.FS.ReadFile(e.Path, 8<<20)
			if err != nil {
				continue
			}
			pkg, _, _ := strings.Cut(strings.TrimSuffix(e.Name, ".list"), ":")
			for _, l := range strings.Split(string(b), "\n") {
				if strings.HasPrefix(l, "/etc/cron") || strings.HasPrefix(l, "/var/spool/cron") {
					c.owned[l] = pkg
				}
			}
		}
	}
	return c.owned[p]
}

// ---- cron ----------------------------------------------------------------------

func (c *collector) cron() {
	add := func(src, defaultUser string, system bool) {
		b, err := c.env.FS.ReadFile(src, 1<<20)
		if err != nil {
			c.env.FileErr("cron", src, err)
			return
		}
		pkg := ""
		if strings.HasPrefix(src, "/etc/cron.d/") {
			pkg = c.pkgOf(src)
			if pkg != "" && !reInterest.MatchString(pkg) {
				c.env.StockSkip++
				return
			}
		}
		entries, envNames := ParseCrontab(string(b), system)
		for _, e := range entries {
			if src == "/etc/crontab" && reStockCron.MatchString(e.Command) {
				c.env.StockSkip++
				continue
			}
			user := e.User
			if user == "" {
				user = defaultUser
			}
			j := c.build(fmt.Sprintf("job:cron:%s:%d", src, e.Line), "cron", user, e.Schedule, fmt.Sprintf("%s:%d", src, e.Line), e.Command, true)
			j.Package, j.EnvKeys = pkg, envNames
			c.jobs = append(c.jobs, j)
		}
	}
	add("/etc/crontab", "root", true)
	if ents, err := c.env.FS.ReadDir("/etc/cron.d", 1000); err == nil {
		for _, e := range ents {
			if e.IsRegular() && reRunName.MatchString(e.Name) {
				add(e.Path, "root", true)
			}
		}
	} else {
		c.env.FileErr("cron", "/etc/cron.d", err)
	}
	if ents, err := c.env.FS.ReadDir("/var/spool/cron/crontabs", 1000); err == nil {
		for _, e := range ents {
			if e.IsRegular() {
				add(e.Path, e.Name, false)
			}
		}
	} else {
		c.env.FileErr("cron", "/var/spool/cron/crontabs", err)
	}
	for _, period := range []string{"hourly", "daily", "weekly", "monthly"} {
		dir := "/etc/cron." + period
		ents, err := c.env.FS.ReadDir(dir, 1000)
		if err != nil {
			c.env.FileErr("cron", dir, err)
			continue
		}
		for _, e := range ents {
			if !reRunName.MatchString(e.Name) || e.IsDir() || e.Mode&0o111 == 0 {
				continue
			}
			if pkg := c.pkgOf(e.Path); pkg != "" && !reInterest.MatchString(pkg) {
				c.env.StockSkip++
				continue
			}
			j := c.build("job:cron:"+e.Path, "cron", "root", "@"+period, e.Path, e.Path, true)
			j.Package = c.pkgOf(e.Path)
			c.jobs = append(c.jobs, j)
		}
	}
}

// ---- shared job construction -----------------------------------------------------

var searchPath = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin", "/snap/bin"}

func (c *collector) toolPresent(t string) bool {
	for _, d := range searchPath {
		if c.env.FS.Exists(path.Join(d, t)) {
			return true
		}
	}
	return false
}

var reScriptTok = regexp.MustCompile(`(?:^|[\s=("'])(/[A-Za-z0-9_./+@-]{2,})`)

func (c *collector) build(id, kind, owner, schedule, source, command string, enabled bool) report.Job {
	j := report.Job{ID: id, Kind: kind, Owner: owner, Schedule: schedule, Enabled: enabled, Source: source,
		Command: redact.Text(command), Scripts: []string{}, Tools: []string{}}
	home := c.homes[owner]
	an := Analyze(command, source)
	tools, hostTools, conts, dests := an.Tools, an.HostTools, an.Containers, an.Dests
	j.SecretRefs = an.Secrets
	j.Destinations, j.DatedOutput, j.Containers = dests, an.Dated, conts
	creds := []report.CredFile(nil)
	for _, m := range reScriptTok.FindAllStringSubmatch(command, -1) {
		p := path.Clean(m[1])
		fi, err := c.env.FS.Lstat(p)
		switch {
		case err != nil:
			if strings.HasSuffix(p, ".sh") || strings.HasSuffix(p, ".py") || strings.HasSuffix(p, ".pl") {
				j.Missing = append(j.Missing, "script "+p)
			}
			continue
		case !fi.IsRegular():
			continue
		}
		head, err := c.env.FS.ReadHead(p, 2)
		if err != nil || (string(head) != "#!" && !strings.HasSuffix(p, ".sh")) {
			continue // a binary or data file, not a script
		}
		s := c.an.Script(p, home, 0)
		j.Scripts = append(j.Scripts, p)
		tools, hostTools, conts, dests = union(tools, s.Tools), union(hostTools, s.HostTools), union(conts, s.Containers), union(dests, s.Destinations)
		j.DatedOutput = j.DatedOutput || s.DatedOutput
		j.SecretRefs = append(j.SecretRefs, s.SecretRefs...)
		creds = mergeCreds(creds, s.Credentials)
	}
	creds = mergeCreds(creds, c.an.credentials(command, hostTools, home))
	j.Tools, j.Containers, j.Destinations, j.Credentials = tools, conts, dests, creds
	j.Scripts = union(nil, j.Scripts)
	for _, t := range hostTools {
		if !c.toolPresent(t) {
			j.Missing = append(j.Missing, "command "+t)
		}
	}
	sort.Strings(j.Missing)
	return j
}

func modeStr(m fs.FileMode) string { return fmt.Sprintf("%04o", uint32(m)) }

var (
	monthNames = map[string]bool{"jan": true, "feb": true, "mar": true, "apr": true, "may": true, "jun": true, "jul": true, "aug": true, "sep": true, "oct": true, "nov": true, "dec": true}
	dayNames   = map[string]bool{"sun": true, "mon": true, "tue": true, "wed": true, "thu": true, "fri": true, "sat": true}
	limits     = [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
)

// validSchedule checks the five cron fields (minute hour dom month dow).
func validSchedule(f []string) bool {
	for i, tok := range f {
		for _, part := range strings.Split(tok, ",") {
			base, step, hasStep := strings.Cut(part, "/")
			if hasStep && (step == "" || strings.Trim(step, "0123456789") != "") {
				return false
			}
			if base == "*" || base == "?" {
				continue
			}
			for _, end := range strings.SplitN(base, "-", 2) {
				if !validValue(end, i) {
					return false
				}
			}
		}
	}
	return true
}

func validValue(v string, field int) bool {
	if v == "" {
		return false
	}
	if strings.Trim(v, "0123456789") == "" {
		n, err := strconv.Atoi(v)
		return err == nil && n >= limits[field][0] && n <= limits[field][1]
	}
	l := strings.ToLower(v)
	return field == 3 && monthNames[l] || field == 4 && dayNames[l]
}
