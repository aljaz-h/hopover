// Package jobs finds cron jobs and systemd timers and analyses the scripts
// they run: tools used, destinations, containers, credentials (names and
// file paths only, never values).
package jobs

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/redact"
	"github.com/aljaz-h/hopover/internal/report"
)

// Tools worth reporting as dependencies.
var toolNames = []string{
	"pg_dump", "pg_dumpall", "pg_restore", "psql", "pgbackrest", "sqlite3", "mysqldump", "mariadb-dump", "mongodump",
	"restic", "borg", "borgmatic", "duplicity", "kopia", "rclone", "rsync", "tar", "zip", "7z", "scp", "gpg", "age",
	"aws", "mc", "docker", "curl", "wget", "ssh", "mail", "certbot", "gzip", "zstd", "xz",
}

var reTools = func() map[string]*regexp.Regexp {
	m := map[string]*regexp.Regexp{}
	for _, t := range toolNames {
		m[t] = regexp.MustCompile(`(?:^|[\s;&|(` + "`" + `"'/])` + regexp.QuoteMeta(t) + `(?:$|[\s;&|)` + "`" + `"'])`)
	}
	return m
}()

var (
	reDocker   = regexp.MustCompile(`docker\s+(?:compose\s+)?(?:exec|run|cp|stop|start|restart|kill|logs)\b(?:\s+-[-\w=]+(?:\s+[^-\s]\S*)?)*?\s+([A-Za-z0-9][A-Za-z0-9_.-]*)`)
	reDated    = regexp.MustCompile(`\$\(\s*date\b|` + "`" + `date\b|\$\{?(?:DATE|TIMESTAMP|NOW|STAMP)\b|date\s+\+`)
	reSource   = regexp.MustCompile(`^\s*(?:source|\.)\s+("?)(/[^\s"';&|]+)`)
	reAbsPath  = regexp.MustCompile(`(?:^|[\s=("'])(/[A-Za-z0-9_./+~-]{2,})`)
	reAssign   = regexp.MustCompile(`^\s*(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)=(.*)$`)
	rePwFlag   = regexp.MustCompile(`(?i)(--(?:pass(?:word|phrase)?|secret|token|api-?key|access-?key))(?:=|\s+)(?:"[^"$]+"|'[^'$]+'|[A-Za-z0-9_./:+@%^!~,]{3,})`)
	reSshpass  = regexp.MustCompile(`\bsshpass\s+-p\s*\S+`)
	reMysqlPw  = regexp.MustCompile(`\s-p[^\s'"=$-]\S*`)
	reDestFlag = regexp.MustCompile(`(?:\s|^)(?:-[A-Za-z]*f|--file|--repo|-r|--target-dir)(?:=|\s+)["']?(` + destTok + `)`)
	reRedirect = regexp.MustCompile(`>>?\s*("?` + destTok + `)`)
	reRemote   = regexp.MustCompile(`(?:^|\s)((?:[A-Za-z0-9_-]+@)?[A-Za-z0-9_.-]+:[^\s:][^\s]*|[A-Za-z0-9_-]+:/?[^\s]*)`)
	reBorgRepo = regexp.MustCompile(`(\S+)::\S+`)
	reEnvDest  = regexp.MustCompile(`(?:RESTIC_REPOSITORY|BORG_REPO|BACKUP_(?:DIR|DEST|PATH|TARGET)|DEST(?:INATION)?(?:_DIR)?|TARGET(?:_DIR)?)=("[^"]*"|'[^']*'|\S+)`)
)

// credential file patterns: kind -> regexp matching a path in the script.
var credPatterns = []struct {
	Kind string
	RE   *regexp.Regexp
}{
	{"pgpass", regexp.MustCompile(`(\S*\.pgpass)\b`)},
	{"rclone-config", regexp.MustCompile(`(\S*rclone\.conf)\b`)},
	{"aws-credentials", regexp.MustCompile(`(\S*\.aws/credentials)\b`)},
	{"mysql-defaults", regexp.MustCompile(`(\S*\.my\.cnf)\b`)},
	{"password-file", regexp.MustCompile(`(?:--password-file|RESTIC_PASSWORD_FILE|--pass-file)[=\s]+["']?(\S+?)["']?(?:\s|$)`)},
	{"env-file", regexp.MustCompile(`(?:--env-file|\bsource|^\.)[=\s]+["']?(/\S*\.env\S*?)["']?(?:\s|$)`)},
	{"ssh-key", regexp.MustCompile(`(?:-i\s+)["']?(\S*id_(?:rsa|ed25519|ecdsa)\S*?)["']?(?:\s|$)`)},
}

// Default credential locations per tool, relative to the job owner's home.
var toolDefaultCreds = map[string][]struct{ Kind, Rel string }{
	"rclone":  {{"rclone-config", ".config/rclone/rclone.conf"}},
	"psql":    {{"pgpass", ".pgpass"}},
	"pg_dump": {{"pgpass", ".pgpass"}}, "pg_dumpall": {{"pgpass", ".pgpass"}},
	"aws":       {{"aws-credentials", ".aws/credentials"}},
	"mysqldump": {{"mysql-defaults", ".my.cnf"}},
}

const maxSourceDepth = 2

// Analysis is what the text of a script or command line reveals.
type Analysis struct {
	Tools      []string // every tool mentioned
	HostTools  []string // tools run on the host (not inside docker exec/run)
	Containers []string // containers the text talks to
	Dests      []string
	Dated      bool
	Secrets    []report.SecretRef
}

var (
	reSegSplit  = regexp.MustCompile(`\|\||&&|\||;`)
	reDockerSeg = regexp.MustCompile(`docker\s+(?:compose\s+)?(?:exec|run)\b`)
	destTok     = "(?:\\$\\([^)]*\\)|\\$\\{[^}]*\\}|`[^`]*`|[^\\s&|;\"'])+"
)

// Analyze extracts tools, containers, destinations and inline credentials.
// where is used for secret locations. Secret values are never returned.
func Analyze(text, where string) Analysis {
	var a Analysis
	toolSet, hostSet, contSet, destSet := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	for i, line := range strings.Split(text, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		if k := strings.Index(trim, " #"); k > 0 {
			trim = trim[:k]
		}
		lineTools := map[string]bool{}
		for _, seg := range reSegSplit.Split(trim, -1) {
			inContainer := reDockerSeg.MatchString(seg)
			for t, re := range reTools {
				if re.MatchString(seg) {
					toolSet[t] = true
					lineTools[t] = true
					if !inContainer || t == "docker" {
						hostSet[t] = true
					}
				}
			}
			if lineTools["rsync"] || lineTools["scp"] {
				f := strings.Fields(seg)
				if len(f) > 1 && (strings.Contains(seg, "rsync") || strings.Contains(seg, "scp")) {
					if last := f[len(f)-1]; !strings.HasPrefix(last, "-") && (strings.Contains(last, "/") || strings.Contains(last, ":")) {
						destSet[strings.Trim(last, `"'`)] = true
					}
				}
			}
		}
		if m := reDocker.FindStringSubmatch(trim); m != nil {
			contSet[m[1]] = true
		}
		if reDated.MatchString(trim) {
			a.Dated = true
		}
		loc := fmt.Sprintf("%s:%d", where, i+1)
		if m := reAssign.FindStringSubmatch(trim); m != nil {
			val := strings.Trim(strings.TrimSpace(m[2]), `"'`)
			if redact.SensitiveKey(m[1]) && val != "" && !strings.HasPrefix(val, "$") && !strings.HasPrefix(val, "`") {
				a.Secrets = append(a.Secrets, report.SecretRef{Name: m[1], Where: loc, Inline: true})
			}
			if m2 := reEnvDest.FindStringSubmatch(trim); m2 != nil {
				destSet[strings.Trim(m2[1], `"'`)] = true
			}
		}
		for _, m := range rePwFlag.FindAllStringSubmatch(trim, -1) {
			a.Secrets = append(a.Secrets, report.SecretRef{Name: strings.ToLower(m[1]), Where: loc, Inline: true})
		}
		if reSshpass.MatchString(trim) {
			a.Secrets = append(a.Secrets, report.SecretRef{Name: "sshpass -p", Where: loc, Inline: true})
		}
		if (strings.Contains(trim, "mysql") || strings.Contains(trim, "mariadb")) && reMysqlPw.MatchString(trim) {
			a.Secrets = append(a.Secrets, report.SecretRef{Name: "-p (mysql password)", Where: loc, Inline: true})
		}
		if lineTools["tar"] || lineTools["restic"] || lineTools["borg"] || lineTools["rsync"] || lineTools["rclone"] || lineTools["pg_dump"] || lineTools["pg_dumpall"] || lineTools["sqlite3"] || lineTools["mysqldump"] {
			for _, m := range reDestFlag.FindAllStringSubmatch(trim, -1) {
				destSet[strings.Trim(m[1], `"'`)] = true
			}
			for _, m := range reRedirect.FindAllStringSubmatch(trim, -1) {
				destSet[strings.Trim(m[1], `"'`)] = true
			}
			if m := reBorgRepo.FindStringSubmatch(trim); m != nil {
				destSet[m[1]] = true
			}
		}
		if lineTools["rclone"] || lineTools["rsync"] || lineTools["scp"] {
			for _, m := range reRemote.FindAllStringSubmatch(trim, -1) {
				if !strings.Contains(m[1], "://") && !strings.HasPrefix(m[1], "http") {
					destSet[m[1]] = true
				}
			}
		}
	}
	a.Tools, a.HostTools, a.Containers, a.Dests = sortedSet(toolSet), sortedSet(hostSet), sortedSet(contSet), cleanDests(destSet)
	return a
}

func cleanDests(set map[string]bool) []string {
	var out []string
	for d := range set {
		d = redact.Text(d)
		if len(d) < 2 || len(d) > 300 || strings.HasPrefix(d, "-") || d == "/dev/null" || strings.HasPrefix(d, "&") {
			continue
		}
		out = append(out, d)
	}
	sort.Strings(out)
	if len(out) > 12 {
		out = out[:12]
	}
	return out
}

func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Analyzer reads and caches scripts.
type Analyzer struct {
	Env     *collect.Env
	Scripts map[string]*report.Script
}

func NewAnalyzer(env *collect.Env) *Analyzer {
	return &Analyzer{Env: env, Scripts: map[string]*report.Script{}}
}

// Script analyses the script at p (and the scripts it sources, to a small
// depth). The result is cached; unreadable files are recorded as such.
func (a *Analyzer) Script(p, home string, depth int) *report.Script {
	if s, ok := a.Scripts[p]; ok {
		return s
	}
	s := &report.Script{Path: p, Tools: []string{}, HostTools: []string{}}
	a.Scripts[p] = s
	fi, err := a.Env.FS.Lstat(p)
	if err != nil {
		s.Error = "not found"
		a.Env.FileErr("scripts", p, err)
		return s
	}
	s.SizeBytes = fi.Size
	b, err := a.Env.FS.ReadFile(p, a.Env.Opts.MaxFileBytes)
	if err != nil {
		s.Error = redact.Text(err.Error())
		a.Env.FileErr("scripts", p, err)
		return s
	}
	s.Readable = true
	text := string(b)
	an := Analyze(text, p)
	s.Tools, s.HostTools, s.Containers, s.Destinations, s.DatedOutput = an.Tools, an.HostTools, an.Containers, an.Dests, an.Dated
	s.SecretRefs = an.Secrets
	s.Credentials = a.credentials(text, s.HostTools, home)
	if depth < maxSourceDepth {
		for _, line := range strings.Split(text, "\n") {
			if m := reSource.FindStringSubmatch(line); m != nil && m[2] != p {
				child := a.Script(m[2], home, depth+1)
				s.Sourced = append(s.Sourced, m[2])
				if child.Readable {
					s.Tools = union(s.Tools, child.Tools)
					s.HostTools = union(s.HostTools, child.HostTools)
					s.Containers = union(s.Containers, child.Containers)
					s.Destinations = union(s.Destinations, child.Destinations)
					s.DatedOutput = s.DatedOutput || child.DatedOutput
					s.SecretRefs = append(s.SecretRefs, child.SecretRefs...)
					s.Credentials = mergeCreds(s.Credentials, child.Credentials)
				}
			}
		}
		sort.Strings(s.Sourced)
	}
	return s
}

func (a *Analyzer) credentials(text string, tools []string, home string) []report.CredFile {
	seen := map[string]report.CredFile{}
	add := func(kind, p string) {
		p = strings.Trim(p, `"'`)
		p = strings.Replace(strings.Replace(p, "${HOME}", home, 1), "$HOME", home, 1)
		if strings.HasPrefix(p, "~/") && home != "" {
			p = path.Join(home, p[2:])
		}
		if !path.IsAbs(p) || strings.ContainsAny(p, "$`") {
			return
		}
		p = path.Clean(p)
		cf := report.CredFile{Path: p, Kind: kind}
		if fi, err := a.Env.FS.Lstat(p); err == nil {
			cf.Exists, cf.Mode = true, fmt.Sprintf("%04o", fi.Mode.Perm())
		}
		seen[p] = cf
	}
	for _, cp := range credPatterns {
		for _, m := range cp.RE.FindAllStringSubmatch(text, -1) {
			add(cp.Kind, m[1])
		}
	}
	if home != "" {
		for _, t := range tools {
			for _, d := range toolDefaultCreds[t] {
				if p := path.Join(home, d.Rel); a.Env.FS.Exists(p) {
					add(d.Kind, p)
				}
			}
		}
	}
	var out []report.CredFile
	for _, k := range sortedKeys(seen) {
		out = append(out, seen[k])
	}
	return out
}

func mergeCreds(a, b []report.CredFile) []report.CredFile {
	seen := map[string]bool{}
	var out []report.CredFile
	for _, c := range append(append([]report.CredFile{}, a...), b...) {
		if !seen[c.Path] {
			seen[c.Path] = true
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func union(a, b []string) []string {
	m := map[string]bool{}
	for _, s := range a {
		m[s] = true
	}
	for _, s := range b {
		m[s] = true
	}
	return sortedSet(m)
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
