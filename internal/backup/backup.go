// Package backup recognises backup setups from the evidence collected
// elsewhere: scheduled jobs, scripts, containers, repositories and folders
// of dump files. Every finding carries the reasons behind it and a
// confidence level.
package backup

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/db"
	"github.com/aljaz-h/hopover/internal/inventory"
	"github.com/aljaz-h/hopover/internal/report"
)

var (
	strongTools   = set("pg_dump", "pg_dumpall", "pgbackrest", "restic", "borg", "borgmatic", "mysqldump", "mariadb-dump", "mongodump", "duplicity", "kopia")
	transferTools = set("rclone", "aws", "mc", "sqlite3")
	weakTools     = set("tar", "rsync", "zip", "7z", "scp")

	reNameLike = regexp.MustCompile(`(?i)back-?up|bkup|(?:^|[^a-z])bak(?:[^a-z]|$)|dump|snapshot|restic|borg|duplic|rsnapshot`)
	reDestLike = regexp.MustCompile(`(?i)back-?up|bkup|\.bak|/bak|dump|archive|snapshot|offsite|^[A-Za-z0-9_-]+:[^/]|^[A-Za-z0-9_-]+@[A-Za-z0-9_.-]+:|^(?:s3|b2|sftp|rest|gs|azure):`)
	reKnownImg = regexp.MustCompile(`(?i)(^|/)(restic|rclone|duplicati|kopia|borgmatic|borgbackup|docker-volume-backup|db-backup|autorestic|resticprofile|pgbackrest|postgres-backup\S*|pgbackups|urbackup|bacula|rsnapshot|volumerize|backrest)(:|@|$)`)
	reSchedKey = regexp.MustCompile(`(?i)CRON|SCHEDULE|INTERVAL|FREQ`)
)

func set(items ...string) map[string]bool {
	m := map[string]bool{}
	for _, i := range items {
		m[i] = true
	}
	return m
}

// Signals are the independent pieces of evidence for one candidate.
type Signals struct {
	Strong, Transfer, Weak                 bool // kinds of backup tool present
	Scheduled                              bool // run by cron, a timer or a scheduler setting
	NameLike, DestLike, Dated, OutputFiles bool // corroborating evidence
}

func (s Signals) corroboration() int {
	n := 0
	for _, b := range []bool{s.NameLike, s.DestLike, s.Dated, s.OutputFiles} {
		if b {
			n++
		}
	}
	return n
}

// Classify turns signals into a confidence level, or "" when there is not
// enough evidence to report the candidate at all.
//
//   - A dedicated backup tool (pg_dump, restic, borg, ...) that is scheduled is high; unscheduled, medium.
//   - rclone/aws/sqlite3-style tools need a corroborating signal to reach high.
//   - tar, rsync, zip, scp alone are never high: they need another signal
//     (backup-like name, backup-like destination, dated output) and a
//     schedule to reach high; without such a signal they stay low.
//   - Without any tool, a backup-like name alone is low.
func Classify(s Signals) string {
	c := s.corroboration()
	switch {
	case s.Strong:
		if s.Scheduled {
			return "high"
		}
		return "medium"
	case s.Transfer:
		switch {
		case c >= 1 && s.Scheduled:
			return "high"
		case c >= 1 || s.Scheduled:
			return "medium"
		}
		return "low"
	case s.Weak:
		// Existing output files do not count here: a tar job that has made
		// archives is still only a tar job.
		w := 0
		for _, b := range []bool{s.NameLike, s.DestLike, s.Dated} {
			if b {
				w++
			}
		}
		switch {
		case w >= 1 && s.Scheduled:
			return "high"
		case w >= 1:
			return "medium"
		}
		return "low"
	case s.NameLike:
		if s.Scheduled && (s.OutputFiles || s.Dated) {
			return "medium"
		}
		return "low"
	}
	return ""
}

func classify(tools []string) (strong, transfer, weak bool) {
	for _, t := range tools {
		strong = strong || strongTools[t]
		transfer = transfer || transferTools[t]
		weak = weak || weakTools[t]
	}
	return
}

func backupTools(tools []string) []string {
	var out []string
	for _, t := range tools {
		if strongTools[t] || transferTools[t] || weakTools[t] {
			out = append(out, t)
		}
	}
	return out
}

type Input struct {
	Env        *collect.Env
	Jobs       []report.Job
	Scripts    map[string]*report.Script // every analysed script
	Referenced map[string]bool           // scripts run by a job
	Inv        *inventory.Found
	Units      []db.Unit
	Volumes    []report.Volume
	Now        time.Time
}

// Detect returns the findings, most confident first.
func Detect(in Input) []report.Backup {
	var out []report.Backup
	used := map[string]bool{} // archive dirs explained by a producer

	// ---- scheduled jobs ----------------------------------------------------
	for _, j := range in.Jobs {
		bt := backupTools(j.Tools)
		name := jobName(j)
		// The name signal looks at names (scripts, cron file, timer), not at
		// the command text, so a destination is not mistaken for a name.
		names := append([]string{path.Base(strings.SplitN(j.Source, ":", 2)[0]), name}, j.Scripts...)
		sig := Signals{Scheduled: j.Enabled, Dated: j.DatedOutput, NameLike: reNameLike.MatchString(strings.Join(names, " "))}
		sig.Strong, sig.Transfer, sig.Weak = classify(j.Tools)
		var reasons []string
		if len(bt) > 0 {
			reasons = append(reasons, "runs "+strings.Join(bt, ", "))
		}
		if sig.Scheduled {
			reasons = append(reasons, fmt.Sprintf("scheduled via %s (%s)", j.Kind, j.Schedule))
		} else {
			reasons = append(reasons, "scheduled job exists but is disabled")
		}
		if sig.NameLike {
			reasons = append(reasons, "job, script or timer name looks like a backup")
		}
		for _, d := range j.Destinations {
			if reDestLike.MatchString(d) {
				sig.DestLike = true
				reasons = append(reasons, "destination "+d+" looks like a backup location")
				break
			}
		}
		if sig.Dated {
			reasons = append(reasons, "output name contains the date")
		}
		var related []string
		var newest time.Time
		files := 0
		dirs := matchDirs(j.Destinations, in.Inv)
		for _, dir := range dirs {
			a := in.Inv.Archives[dir]
			sig.OutputFiles = true
			files += a.Files
			related = append(related, "backup:dumps:"+dir)
			if a.Newest.After(newest) {
				newest = a.Newest
			}
			reasons = append(reasons, fmt.Sprintf("output folder %s holds %d dump/archive files (newest %s)", dir, a.Files, a.Newest.UTC().Format("2006-01-02")))
		}
		conf := Classify(sig)
		if conf == "" || (len(bt) == 0 && !sig.NameLike) {
			continue
		}
		if conf != "low" {
			for _, dir := range dirs {
				used[dir] = true
				if age := in.Now.Sub(in.Inv.Archives[dir].Newest); sig.Scheduled && age > 35*24*time.Hour {
					in.Env.Warn("backups", name, fmt.Sprintf("newest output in %s is %d days old although the job is scheduled: the backup may be failing", dir, int(age.Hours()/24)))
				}
			}
		}
		b := report.Backup{ID: "backup:job:" + j.ID, Kind: "job", Name: name, Path: firstOr(j.Scripts, j.Source), Confidence: conf,
			Tools: bt, Reasons: reasons, Related: related, FileCount: files}
		if !newest.IsZero() {
			b.Newest = newest.UTC().Format(time.RFC3339)
		}
		out = append(out, b)
	}

	// ---- scripts that no job runs ---------------------------------------------
	for _, p := range inventory.SortedKeys(in.Scripts) {
		s := in.Scripts[p]
		if in.Referenced[p] || !s.Readable {
			continue
		}
		bt := backupTools(s.Tools)
		sig := Signals{Dated: s.DatedOutput, NameLike: reNameLike.MatchString(p)}
		sig.Strong, sig.Transfer, sig.Weak = classify(s.Tools)
		reasons := []string{}
		if len(bt) > 0 {
			reasons = append(reasons, "uses "+strings.Join(bt, ", "))
		}
		reasons = append(reasons, "no cron job or timer runs this script")
		if sig.NameLike {
			reasons = append(reasons, "name or path looks like a backup")
		}
		for _, d := range s.Destinations {
			if reDestLike.MatchString(d) {
				sig.DestLike = true
				reasons = append(reasons, "destination "+d+" looks like a backup location")
				break
			}
		}
		if sig.Dated {
			reasons = append(reasons, "output name contains the date")
		}
		var related []string
		dirs := matchDirs(s.Destinations, in.Inv)
		for _, dir := range dirs {
			sig.OutputFiles = true
			related = append(related, "backup:dumps:"+dir)
			reasons = append(reasons, "output folder "+dir+" holds dump/archive files")
		}
		conf := Classify(sig)
		if conf == "" || (len(bt) == 0 && !sig.NameLike) {
			continue
		}
		// An unscheduled script that merely uses tar or rsync is far too
		// common (installers, helpers) to report without a name or a
		// backup-like destination.
		if !sig.Strong && !sig.Transfer && !sig.NameLike && !sig.DestLike {
			continue
		}
		if conf == "high" { // an unscheduled script cannot be high
			conf = "medium"
		}
		if conf != "low" {
			for _, dir := range dirs {
				used[dir] = true
			}
		}
		out = append(out, report.Backup{ID: "backup:script:" + p, Kind: "script", Name: path.Base(p), Path: p,
			Confidence: conf, Tools: bt, Reasons: reasons, Related: related})
	}

	// ---- containers --------------------------------------------------------------
	for _, u := range in.Units {
		known := reKnownImg.MatchString(u.Image.Ref)
		nameLike := reNameLike.MatchString(u.Container + " " + u.Service)
		if !known && !nameLike {
			continue
		}
		sig := Signals{Strong: known, NameLike: nameLike}
		var reasons []string
		if known {
			reasons = append(reasons, "image "+u.Image.Ref+" is a known backup tool")
		}
		if nameLike {
			reasons = append(reasons, "container or service name looks like a backup")
		}
		for _, k := range u.EnvKeys {
			if reSchedKey.MatchString(k) {
				sig.Scheduled = true
				reasons = append(reasons, "has a schedule setting ("+k+")")
				break
			}
		}
		if u.Running {
			reasons = append(reasons, "container is running")
		}
		var srcs []string
		for _, m := range u.Mounts {
			if m.Source != "" && m.Type != "tmpfs" && !strings.HasSuffix(m.Source, "docker.sock") {
				srcs = append(srcs, m.Source)
			}
		}
		if len(srcs) > 0 {
			reasons = append(reasons, fmt.Sprintf("mounts %d host path(s)/volume(s)", len(srcs)))
		}
		conf := Classify(sig)
		if conf == "" {
			continue
		}
		out = append(out, report.Backup{ID: "backup:container:" + u.Label(), Kind: "container", Name: u.Label(), Confidence: conf, Reasons: reasons})
	}

	// ---- repositories & dump folders ------------------------------------------------
	for _, dir := range inventory.SortedKeys(in.Inv.Repos) {
		kind := in.Inv.Repos[dir]
		out = append(out, report.Backup{ID: "backup:repo:" + dir, Kind: "repository", Name: kind + " repository", Path: dir, Confidence: "high",
			Tools: []string{kind}, Reasons: []string{"directory structure matches a " + kind + " repository"}})
	}
	for _, dir := range inventory.SortedKeys(in.Inv.Archives) {
		a := in.Inv.Archives[dir]
		if inRepo(dir, in.Inv.Repos) {
			continue
		}
		nameLike := reNameLike.MatchString(dir)
		if a.Files < 2 && !(a.Files >= 1 && nameLike) {
			continue
		}
		reasons := []string{fmt.Sprintf("%d dump/archive files (%s), newest %s", a.Files, extList(a.Exts), a.Newest.UTC().Format("2006-01-02"))}
		conf := "low"
		if nameLike {
			reasons = append(reasons, "folder name looks like a backup location")
		}
		if a.Dated >= 3 {
			reasons = append(reasons, fmt.Sprintf("%d file names contain dates", a.Dated))
		}
		if (nameLike && a.Files >= 2) || a.Dated >= 3 {
			conf = "medium"
		}
		var related []string
		if used[dir] {
			conf = "high"
			reasons = append(reasons, "a scheduled job or script writes here")
			for _, o := range out {
				for _, r := range o.Related {
					if r == "backup:dumps:"+dir {
						related = append(related, o.ID)
					}
				}
			}
		}
		out = append(out, report.Backup{ID: "backup:dumps:" + dir, Kind: "dump-folder", Name: path.Base(dir), Path: dir, Confidence: conf,
			Reasons: reasons, Related: related, FileCount: a.Files, Newest: a.Newest.UTC().Format(time.RFC3339)})
	}
	for _, v := range in.Volumes {
		if reNameLike.MatchString(v.Name) {
			out = append(out, report.Backup{ID: "backup:volume:" + v.Name, Kind: "volume", Name: v.Name, Confidence: "low",
				Reasons: []string{"volume name looks like a backup store"}})
		}
	}

	rank := map[string]int{"high": 0, "medium": 1, "low": 2}
	sort.SliceStable(out, func(i, j int) bool {
		if rank[out[i].Confidence] != rank[out[j].Confidence] {
			return rank[out[i].Confidence] < rank[out[j].Confidence]
		}
		return out[i].ID < out[j].ID
	})
	if out == nil {
		out = []report.Backup{}
	}
	return out
}

func jobName(j report.Job) string {
	if len(j.Scripts) > 0 {
		return path.Base(j.Scripts[0])
	}
	if j.Kind == "systemd-timer" {
		return path.Base(j.Source)
	}
	c := j.Command
	if len(c) > 60 {
		c = c[:60] + "…"
	}
	return c
}

func firstOr(l []string, d string) string {
	if len(l) > 0 {
		return l[0]
	}
	return d
}

func extList(m map[string]int) string {
	var k []string
	for e := range m {
		k = append(k, e)
	}
	sort.Strings(k)
	return strings.Join(k, " ")
}

func inRepo(dir string, repos map[string]string) bool {
	for r := range repos {
		if dir == r || strings.HasPrefix(dir, r+"/") {
			return true
		}
	}
	return false
}

// matchDirs returns archive folders that a set of destinations points into.
// A destination such as /srv/backups/db-$(date +%F).sql.gz points at
// /srv/backups.
func matchDirs(dests []string, inv *inventory.Found) []string {
	seen := map[string]bool{}
	for _, d := range dests {
		if !strings.HasPrefix(d, "/") {
			continue
		}
		if i := strings.IndexAny(d, "$*`"); i >= 0 {
			d = d[:i]
			if j := strings.LastIndex(d, "/"); j >= 0 {
				d = d[:j+1]
			}
		}
		base := strings.TrimSuffix(d, "/")
		if base == "" {
			continue
		}
		for dir := range inv.Archives {
			if dir == base || strings.HasPrefix(dir, base+"/") || path.Dir(d) == dir {
				seen[dir] = true
			}
		}
	}
	return inventory.SortedKeys(seen)
}
