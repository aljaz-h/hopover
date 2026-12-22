// Package migrate turns a report and a selection into a resumable bash script
// that runs on the NEW server and pulls from the old one over temporary SSH.
//
// The script contains no secret values: only hosts, paths and names taken from
// the report, each validated and single-quoted. It never deletes anything on
// the old server; it only stops containers and disables the selected jobs at
// cutover, and can undo both.
package migrate

import (
	_ "embed"
	"fmt"
	"net"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/aljaz-h/hopover/internal/report"
	"github.com/aljaz-h/hopover/internal/selection"
)

//go:embed runtime.sh
var runtime string

// Options describe the migration.
type Options struct {
	Report      *report.Report
	Selected    []string
	OldHost     string
	OldUser     string
	OldPort     int
	KeyPath     string // private key on the new server (optional; default ssh identities)
	Fingerprint string // SHA256:... host key fingerprint of the old server
	OldSudo     bool   // use sudo -n on the old server (SSH user is not root)
	Version     string
}

// Result is the generated script and what a human still has to do.
type Result struct {
	Script   []byte
	Manual   []string // things the script will not do
	Notes    []string
	Warnings []string // reasons this script would not do what the person expects
}

var (
	reHost  = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	reUser  = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	reFP    = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)
	reName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	reImage = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/@-]{0,255}$`)
	reID    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	reSub   = regexp.MustCompile(`^[0-9a-fA-F:.]+/[0-9]{1,3}$`)
)

// q single-quotes s for bash.
func q(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func okPath(p string) bool {
	if p == "" || p[0] != '/' || path.Clean(p) != p || p == "/" {
		return false
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// Paths that are never copied: system folders, what decides who can log in or become root, kernel
// views and docker's own state. A container may mount any of them (/etc/localtime, /etc/hosts,
// /var/log), and copying them would break this server or replace its accounts and login keys.
// denyExact names folders whose contents may be copied one by one, but never as a whole.
var denyExact = set("/etc", "/usr", "/var", "/home", "/root", "/opt", "/srv", "/lib", "/bin", "/sbin", "/boot", "/mnt", "/media", "/tmp", "/var/tmp",
	"/var/lib", "/var/log", "/var/cache", "/var/spool", "/usr/local", "/usr/local/bin", "/usr/local/sbin", "/usr/local/lib", "/usr/share")
var denyPrefix = []string{"/proc", "/sys", "/dev", "/run", "/boot", "/var/run", "/snap", "/lost+found",
	"/usr/bin", "/usr/sbin", "/usr/lib", "/usr/lib32", "/usr/lib64", "/usr/libexec", "/usr/share/zoneinfo", "/usr/share/ca-certificates", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32",
	"/var/lib/docker", "/var/lib/containerd", "/var/lib/hopover", "/var/lib/dpkg", "/var/lib/apt", "/var/lib/systemd", "/var/lib/cloud", "/var/lib/snapd", "/var/lib/dbus", "/var/spool/cron",
	"/etc/ssh", "/etc/shadow", "/etc/shadow-", "/etc/gshadow", "/etc/gshadow-", "/etc/passwd", "/etc/passwd-", "/etc/group", "/etc/group-", "/etc/subuid", "/etc/subgid",
	"/etc/sudoers", "/etc/sudoers.d", "/etc/pam.d", "/etc/security", "/etc/polkit-1", "/etc/nsswitch.conf", "/etc/login.defs", "/etc/shells",
	"/etc/hostname", "/etc/hosts", "/etc/resolv.conf", "/etc/machine-id", "/etc/fstab", "/etc/crypttab", "/etc/mtab", "/etc/netplan", "/etc/network", "/etc/NetworkManager", "/etc/ufw", "/etc/iptables", "/etc/nftables.conf",
	"/etc/systemd", "/etc/init.d", "/etc/rc.local", "/etc/crontab", "/etc/cron.d", "/etc/cron.hourly", "/etc/cron.daily", "/etc/cron.weekly", "/etc/cron.monthly",
	"/etc/apt", "/etc/ld.so.conf", "/etc/ld.so.conf.d", "/etc/ld.so.preload", "/etc/ld.so.cache", "/etc/profile", "/etc/profile.d", "/etc/environment", "/etc/bash.bashrc",
	"/etc/localtime", "/etc/timezone", "/etc/os-release", "/etc/docker", "/etc/cloud", "/etc/ssl/certs", "/etc/ca-certificates", "/etc/ca-certificates.conf"}

func set(ps ...string) map[string]bool {
	m := map[string]bool{}
	for _, p := range ps {
		m[p] = true
	}
	return m
}

// Copyable reports whether Hopover would ever copy p (not a system path).
func Copyable(p string) bool { return copyable(p) }

func copyable(p string) bool {
	if !okPath(p) || denyExact[p] || strings.Contains(p+"/", "/.ssh/") {
		return false
	}
	for _, d := range denyPrefix {
		if under(p, d) {
			return false
		}
	}
	return true
}

func under(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }

type proj struct {
	n       int
	p       *report.ComposeProject
	files   []string
	running map[string]bool // service -> had a running container
}

func (pr proj) fn() string { return "dc_p" + strconv.Itoa(pr.n) }

type stepDef struct{ phase, id, desc string }

type gen struct {
	o      Options
	r      *report.Report
	sel    map[string]bool
	projs  []proj
	manual []string
	notes  []string

	vols   []report.Volume // volumes that are copied
	pgData map[string]bool // paths restored from a dump, never copied raw
}

func (g *gen) man(f string, a ...any)  { g.manual = append(g.manual, fmt.Sprintf(f, a...)) }
func (g *gen) note(f string, a ...any) { g.notes = append(g.notes, fmt.Sprintf(f, a...)) }

// Generate validates everything it embeds, then renders the script.
func Generate(o Options) (*Result, error) {
	if o.Report == nil {
		return nil, fmt.Errorf("no report")
	}
	if !validHost(o.OldHost) {
		return nil, fmt.Errorf("invalid --old-host %q", o.OldHost)
	}
	if !reUser.MatchString(o.OldUser) {
		return nil, fmt.Errorf("invalid --old-user %q", o.OldUser)
	}
	if o.OldPort == 0 {
		o.OldPort = 22
	}
	if o.OldPort < 1 || o.OldPort > 65535 {
		return nil, fmt.Errorf("invalid --old-port %d", o.OldPort)
	}
	if !reFP.MatchString(o.Fingerprint) {
		return nil, fmt.Errorf("--old-host-fingerprint must look like SHA256:<43 base64 characters> (get it with: ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub on the old server)")
	}
	if o.KeyPath != "" && !okPath(o.KeyPath) {
		return nil, fmt.Errorf("--ssh-key must be a clean absolute path")
	}
	idx := selection.Build(o.Report)
	res := idx.Evaluate(o.Selected)
	for _, w := range res.Warnings {
		if w.Severity == "error" {
			return nil, fmt.Errorf("the selection has an error: %s", w.Message)
		}
	}
	if res.Selected == 0 {
		return nil, fmt.Errorf("nothing is selected")
	}
	g := &gen{o: o, r: o.Report, sel: map[string]bool{}, pgData: map[string]bool{}}
	for _, id := range o.Selected {
		g.sel[id] = true
	}
	return g.render(res)
}

func validHost(h string) bool {
	if ip := net.ParseIP(h); ip != nil {
		return true
	}
	return reHost.MatchString(h)
}

func (g *gen) render(res selection.Result) (*Result, error) {
	var w strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&w, f+"\n", a...) }
	var steps []stepDef
	// rs emits one run_step line and records it for the progress manifest.
	rs := func(phase, id, desc, fn string) {
		steps = append(steps, stepDef{phase, id, desc})
		p("  run_step %s %s %s", id, q(desc), fn)
	}

	g.pickProjects()
	pgs := g.pickPostgres()
	paths := g.copyPaths()
	vols := g.pickVolumes()
	g.vols = vols
	nets := g.pickNetworks()
	imgs := g.pickImages()
	jobs := g.pickJobs()
	need := g.needBytes()
	ports := g.hostPorts()

	p("#!/usr/bin/env bash")
	p("# Generated by Hopover %s from a scan taken %s of %s.", orDev(g.o.Version), safeComment(g.r.GeneratedAt), safeComment(g.r.Host.Hostname))
	p("# Run as root on the NEW server. It pulls from the old server over temporary SSH.")
	p("# It never deletes data on the old server. At cutover it stops the selected containers and")
	p("# disables the selected jobs there (undo with: rollback-old). It holds no secret values.")
	p("# Scheduled jobs are NOT enabled here until you run enable-jobs after testing.")
	p("set -Eeuo pipefail")
	p("OLD_HOST=%s", q(g.o.OldHost))
	p("OLD_USER=%s", q(g.o.OldUser))
	p("OLD_PORT=%s", q(strconv.Itoa(g.o.OldPort)))
	p("OLD_KEY=%s", q(g.o.KeyPath))
	p("OLD_FINGERPRINT=%s", q(g.o.Fingerprint))
	p("OLD_SUDO=%d", b2i(g.o.OldSudo))
	p("NEED_BYTES=%d", need)
	p("")
	w.WriteString(runtime)
	p("")

	// ---- pre-flight ----
	p("step_preflight() {")
	p("  command -v ssh >/dev/null && command -v ssh-keyscan >/dev/null || die 'ssh client is missing (apt-get install openssh-client)'")
	p("  [ -z \"$OLD_KEY\" ] || [ -r \"$OLD_KEY\" ] || die \"SSH key $OLD_KEY is not readable\"")
	p("  . /etc/os-release; case \"${ID:-}\" in ubuntu|debian) ;; *) die \"unsupported OS ${ID:-unknown}: Ubuntu or Debian only\";; esac")
	p("  [ \"$(uname -m)\" = x86_64 ] || die 'x86-64 only'")
	p("  setup_ssh; pin_host_key")
	p("  old true || die \"cannot log in to $OLD_USER@$OLD_HOST (is the temporary SSH key installed there?)\"")
	p("  old_root true || die 'the SSH user cannot become root on the old server (use root, or sudo set to NOPASSWD and --old-sudo)'")
	p("  old_root 'command -v rsync >/dev/null' || die 'rsync is not installed on the old server'")
	p("  old_root 'command -v docker >/dev/null' || die 'docker is not available on the old server'")
	p("  local avail; avail=$(df -P -B1 / | awk 'NR==2{print $4}')")
	p("  [ -d /var/lib/docker ] && avail=$(df -P -B1 /var/lib/docker | awk 'NR==2{print $4}')")
	p("  if [ \"$avail\" -lt $(( NEED_BYTES + NEED_BYTES / 5 )) ]; then die \"not enough free disk: need about $(( (NEED_BYTES + NEED_BYTES / 5) / 1048576 )) MiB, have $(( avail / 1048576 )) MiB\"; fi")
	for _, c := range paths {
		p("  note_existing %s", q(c))
	}
	for _, v := range vols {
		p("  note_existing %s", q(v.Mountpoint))
	}
	for _, port := range ports {
		p("  if ss -H -ltn 'sport = :%d' 2>/dev/null | grep -q .; then warn 'port %d is already in use on this server'; fi", port, port)
	}
	if g.r.Host.Docker.Version != "" {
		p("  log 'old server runs Docker %s; keep the new one at the same major version or newer'", safeComment(g.r.Host.Docker.Version))
	}
	p("  log 'pre-flight passed'")
	p("}")
	p("")

	// ---- packages ----
	p("step_packages() {")
	p("  export DEBIAN_FRONTEND=noninteractive")
	p("  apt-get update -qq >>\"$STATE/logs/apt.log\" 2>&1")
	pkgs := "rsync openssh-client ca-certificates"
	if len(g.sqliteFiles()) > 0 {
		// The final verification checks every copied SQLite file with sqlite3; without it the check would be skipped silently.
		pkgs += " sqlite3"
	}
	p("  apt-get install -y -qq %s >>\"$STATE/logs/apt.log\" 2>&1", pkgs)
	p("  if ! command -v docker >/dev/null 2>&1; then")
	p("    apt-get install -y -qq docker.io docker-compose-v2 >>\"$STATE/logs/apt.log\" 2>&1 || die 'could not install Docker from the distribution; install Docker Engine and the compose plugin by hand, then run this again'")
	p("  fi")
	p("  docker compose version >/dev/null 2>&1 || die 'the docker compose plugin is missing'")
	p("  systemctl enable --now docker >/dev/null 2>&1 || true")
	p("}")
	p("")

	p("step_networks() {")
	for _, n := range nets {
		args := []string{q(n.Name), q(n.Driver), strconv.Itoa(b2i(n.IPv6))}
		for _, s := range n.Subnets {
			args = append(args, q(s))
		}
		p("  ensure_network %s", strings.Join(args, " "))
	}
	p("  :")
	p("}")
	p("")

	p("step_images() {")
	for _, im := range imgs {
		p("  %s", im)
	}
	p("  :")
	p("}")
	p("")

	// compose helpers
	for _, pr := range g.projs {
		var fl []string
		for _, f := range pr.files {
			fl = append(fl, "-f "+q(f))
		}
		p("%s() { docker compose -p %s --project-directory %s %s \"$@\"; }", pr.fn(), q(pr.p.Name), q(pr.p.WorkingDir), strings.Join(fl, " "))
	}
	p("")

	p("step_copy_first() {")
	for _, c := range paths {
		p("  copy_from_old %s%s", q(c), g.exclFor(c))
	}
	p("  :")
	p("}")
	p("")

	p("step_volumes() {")
	for _, v := range vols {
		p("  docker volume inspect %s >/dev/null 2>&1 || docker volume create %s >/dev/null", q(v.Name), q(v.Name))
		p("  copy_from_old %s", q(v.Mountpoint))
	}
	p("  :")
	p("}")
	p("")

	// jobs
	p("step_jobs_pending() {")
	for _, j := range jobs.keep {
		p("  copy_to_pending %s", q(j))
	}
	p("  :")
	p("}")
	p("")

	// ---- cutover ----
	p("step_cut_disable_jobs() {")
	p("  rm -f \"$STATE/manual-disable\"")
	for i, j := range jobs.disable {
		p("  %s", j.disableCmd(i))
	}
	p("  :")
	p("}")
	p("step_cut_stop_apps() {")
	p("  downtime_start")
	p("  : >>\"$STATE/stopped-containers\"")
	for _, c := range g.stopList(false) {
		// Recorded first: if the connection drops right after the stop, rollback still knows about it.
		p("  echo %s >>\"$STATE/stopped-containers\"", q(c))
		p("  old_root %s || die %s", q("docker stop -t 30 "+q(c)), q("could not stop "+c+" on the old server"))
	}
	p("  :")
	p("}")
	for i, pg := range pgs {
		p("step_cut_dump_pg%d() {", i+1)
		p("  local f=\"$STATE/dumps/pg%d.sql\"", i+1)
		p("  old_root %s >\"$f.part\"", q("docker exec "+q(pg.Container)+` sh -c 'pg_dumpall -U "${POSTGRES_USER:-postgres}"'`))
		p("  tail -n 3 \"$f.part\" | grep -q 'PostgreSQL database cluster dump complete' || die 'the PostgreSQL dump is incomplete; not continuing'")
		p("  mv \"$f.part\" \"$f\"; sha256sum \"$f\" >\"$f.sha256\"")
		p("}")
	}
	p("step_cut_stop_db() {")
	p("  downtime_start")
	for _, c := range g.stopList(true) {
		p("  echo %s >>\"$STATE/stopped-containers\"", q(c))
		p("  old_root %s || die %s", q("docker stop -t 60 "+q(c)), q("could not stop "+c+" on the old server"))
	}
	p("  :")
	p("}")
	p("step_cut_final_sync() {")
	p("  export FINAL=1")
	for _, c := range paths {
		p("  copy_from_old %s%s", q(c), g.exclFor(c))
	}
	for _, v := range vols {
		p("  copy_from_old %s", q(v.Mountpoint))
	}
	for _, s := range g.sqliteFiles() {
		p("  copy_maybe %s", q(s))
	}
	p("  FINAL=0")
	p("}")
	p("")

	// ---- start ----
	for i, pg := range pgs {
		pr := g.projByName(pg.Project)
		p("step_start_restore_pg%d() {", i+1)
		p("  # Checked again here: everything in the new database is dropped before the dump goes in.")
		p("  tail -n 3 \"$STATE/dumps/pg%d.sql\" 2>/dev/null | grep -q 'PostgreSQL database cluster dump complete' || die \"the saved dump $STATE/dumps/pg%d.sql is missing or incomplete; the new database was not touched\"", i+1, i+1)
		p("  %s up -d --no-deps %s >>\"$STATE/logs/docker.log\" 2>&1", pr.fn(), q(pg.Service))
		p("  local c; c=$(%s ps -q %s | head -n1); [ -n \"$c\" ] || die 'database container did not start'", pr.fn(), q(pg.Service))
		p("  pg_wait \"$c\"")
		p("  # Start from a clean cluster so a repeated restore cannot double the rows of tables without a primary key.")
		p("  # That includes the database called postgres: an app without POSTGRES_DB keeps its tables there.")
		p("  docker exec -i \"$c\" sh -c 'psql -q -U \"${POSTGRES_USER:-postgres}\" -d template1' >>\"$STATE/logs/pg-restore%d.out\" 2>&1 <<'HOPOVER_SQL' || die 'could not empty the new PostgreSQL before the restore'", i+1)
		p("select pg_terminate_backend(pid) from pg_stat_activity where datname is not null and pid <> pg_backend_pid();")
		p("select format('drop database if exists %%I', datname) from pg_database where not datistemplate \\gexec")
		p("select 'create database postgres' where not exists (select 1 from pg_database where datname = 'postgres') \\gexec")
		p("HOPOVER_SQL")
		p("  docker exec -i \"$c\" sh -c 'psql -q -U \"${POSTGRES_USER:-postgres}\" -d postgres' <\"$STATE/dumps/pg%d.sql\" >\"$STATE/logs/pg-restore%d.out\" 2>\"$STATE/logs/pg-restore%d.err\" || die 'the restore was cut off before the end of the dump (see the PostgreSQL container log); run the same command again'", i+1, i+1, i+1)
		p("  if grep -E '^psql:.*ERROR' \"$STATE/logs/pg-restore%d.err\" | grep -vqE 'already exists|cannot be dropped|current user cannot be dropped'; then die \"restore reported errors: see $STATE/logs/pg-restore%d.err (it may contain data fragments; do not share it)\"; fi", i+1, i+1)
		p("}")
	}
	for _, pr := range g.projs {
		p("step_start_p%d() {", pr.n)
		p("  local c")
		for _, s := range pr.p.StartOrder {
			if !pr.running[s] {
				continue
			}
			p("  %s up -d --no-deps %s >>\"$STATE/logs/docker.log\" 2>&1", pr.fn(), q(s))
			p("  c=$(%s ps -q %s | head -n1); [ -z \"$c\" ] || wait_ready \"$c\" || true", pr.fn(), q(s))
		}
		p("  :")
		p("}")
	}
	p("")

	nothing := g.nothingToStart()
	g.finishManual() // before the checklist and the plan are written, so that they list everything

	// ---- verify ----
	p("step_verify() {")
	p("  local bad=0 c st want got")
	p("  : >\"$STATE/checks.tsv\"")
	if nothing != "" {
		p("  check bad %s", q(nothing))
	}
	for _, pr := range g.projs {
		for _, s := range pr.p.StartOrder {
			if !pr.running[s] {
				continue
			}
			p("  c=$(%s ps -q %s | head -n1); st=$([ -n \"$c\" ] && docker inspect -f '{{.State.Status}}' \"$c\" || echo missing)", pr.fn(), q(s))
			p("  if [ \"$st\" = running ]; then check ok %s; else check bad %s; fi", q(pr.p.Name+"/"+s+" is running"), q(pr.p.Name+"/"+s+" is NOT running"))
		}
	}
	for i, pg := range pgs {
		pr := g.projByName(pg.Project)
		p("  c=$(%s ps -q %s | head -n1)", pr.fn(), q(pg.Service))
		p("  if docker exec \"$c\" sh -c 'psql -tAq -U \"${POSTGRES_USER:-postgres}\" -d postgres -c \"select 1\"' >/dev/null 2>&1; then")
		p("    want=$(grep -c '^CREATE DATABASE ' \"$STATE/dumps/pg%d.sql\" || true)", i+1)
		p("    got=$(docker exec \"$c\" sh -c 'psql -tAq -U \"${POSTGRES_USER:-postgres}\" -d postgres -c \"select count(*) from pg_database where not datistemplate and datname <> '\\''postgres'\\''\"' | tr -d '[:space:]')")
		p("    if [ \"$want\" = \"$got\" ]; then check ok \"PostgreSQL %d has $got database(s), as in the dump\"; else check bad \"PostgreSQL %d: dump has $want database(s), new server has $got\"; fi", i+1, i+1)
		p("  else check bad 'PostgreSQL %d does not answer'; fi", i+1)
	}
	for _, s := range g.sqliteFiles() {
		if !strings.HasSuffix(s, "-wal") && !strings.HasSuffix(s, "-shm") && !strings.HasSuffix(s, "-journal") {
			p("  if [ ! -f %s ]; then check skip %s", q(s), q("SQLite "+s+": the file is not on this server (the old server no longer had it at the final copy, or it was removed here)"))
			p("  elif ! command -v sqlite3 >/dev/null 2>&1; then check skip %s", q("SQLite "+s+": the sqlite3 program is not installed here"))
			p("  elif [ \"$(sqlite3 -readonly %s 'PRAGMA integrity_check;' 2>/dev/null)\" = ok ]; then check ok %s; else check bad %s; fi", q(s), q("SQLite integrity "+s), q("SQLite integrity check failed: "+s))
		}
	}
	p("  if ss -H -ltn 2>/dev/null | awk '{print $4}' | grep -qE '(^|:)81$' && ! ss -H -ltn | awk '{print $4}' | grep -E '(^|:)81$' | grep -qE '^(127\\.0\\.0\\.1|\\[::1\\]):'; then check note 'port 81 (a web admin UI) listens on all interfaces; bind it to localhost'; fi")
	p("  [ \"$bad\" = 0 ] || die 'verification did not pass (see the checks above)'")
	p("  log 'verification passed'")
	p("  downtime_end")
	p("}")
	p("")

	// ---- phases ----
	p("phase_prepare() {")
	rs("prepare", "preflight", "checks on this server and the old one", "step_preflight")
	rs("prepare", "packages", "install rsync, ssh client, Docker", "step_packages")
	rs("prepare", "networks", "create external networks", "step_networks")
	rs("prepare", "images", "pull or copy the exact images", "step_images")
	p("}")
	p("phase_copy() {")
	p("  setup_ssh; pin_host_key")
	rs("copy", "copy-first", "first copy of project folders and bind mounts (apps keep running)", "step_copy_first")
	rs("copy", "volumes", "first copy of named volumes", "step_volumes")
	rs("copy", "jobs-pending", "save job definitions (not enabled)", "step_jobs_pending")
	p("}")
	p("phase_cutover() {")
	p("  setup_ssh; pin_host_key")
	if nothing != "" {
		p("  warn %s", q(nothing))
	}
	p("  confirm \"CUTOVER: this stops the selected containers and disables the selected jobs on $OLD_HOST. Nothing is deleted there; rollback-old undoes it.\" cutover")
	rs("cutover", "cut-disable-jobs", "disable selected jobs on the old server", "step_cut_disable_jobs")
	rs("cutover", "cut-stop-apps", "stop selected app containers on the old server", "step_cut_stop_apps")
	for i := range pgs {
		rs("cutover", fmt.Sprintf("cut-dump-pg%d", i+1), fmt.Sprintf("dump PostgreSQL %d", i+1), fmt.Sprintf("step_cut_dump_pg%d", i+1))
	}
	rs("cutover", "cut-stop-db", "stop database containers on the old server", "step_cut_stop_db")
	rs("cutover", "cut-final-sync", "final copy while everything is stopped", "step_cut_final_sync")
	p("  phase_start")
	p("}")
	p("phase_start() {")
	p("  [ -e \"$STATE/done/cut-final-sync\" ] || die 'the final copy of the cutover has not run, so the old apps may still be live. Run: cutover'")
	p("  confirm 'START: copies run here now. Until DNS moves they can talk to live external services (mail, webhooks, payment APIs). Continue?' start")
	for i := range pgs {
		rs("start", fmt.Sprintf("start-restore-pg%d", i+1), fmt.Sprintf("restore PostgreSQL %d", i+1), fmt.Sprintf("step_start_restore_pg%d", i+1))
	}
	for _, pr := range g.projs {
		rs("start", fmt.Sprintf("start-p%d", pr.n), "start "+pr.p.Name+" in dependency order", fmt.Sprintf("step_start_p%d", pr.n))
	}
	p("  phase_verify")
	p("}")
	p("phase_verify() { CURRENT_STEP=verify; event start verify; step_verify; event done verify; CURRENT_STEP=''; checklist; }")
	steps = append(steps, stepDef{"verify", "verify", "verification of the new server"})
	p("")

	p("enable_jobs() {")
	p("  [ -e \"$STATE/done/cut-disable-jobs\" ] || die 'the jobs are still enabled on the old server (no cutover, or it was rolled back): they would run twice'")
	p("  confirm 'Enable the saved jobs on THIS server? Do this only after testing the copies and moving DNS.'")
	for _, j := range jobs.install {
		p("  %s", j)
	}
	for _, m := range jobs.manualMerge {
		p("  log %s", q(m))
	}
	p("  : >\"$STATE/jobs-enabled\"")
	p("  log 'jobs enabled. Test your backups now.'")
	p("}")
	p("")

	p("rollback_old() {")
	p("  local bad=0")
	p("  setup_ssh; pin_host_key")
	p("  confirm \"ROLLBACK: stops the copies started on THIS server, then restarts the containers and re-enables the jobs that were stopped on $OLD_HOST. Data on this server is kept.\"")
	p("  # Never two live copies: the new ones stop first (docker stop only; nothing is removed).")
	for i := len(g.projs) - 1; i >= 0; i-- {
		p("  %s stop >>\"$STATE/logs/docker.log\" 2>&1 || warn %s", g.projs[i].fn(), q("could not stop "+g.projs[i].p.Name+" on this server"))
	}
	p("  # Jobs enabled here would run on both servers: take them out again (only what enable-jobs installed).")
	p("  if [ -e \"$STATE/jobs-enabled\" ]; then")
	for _, u := range jobs.uninstall {
		p("    %s", u)
	}
	p("    rm -f \"$STATE/jobs-enabled\"; log 'the jobs enabled on this server were removed again'")
	p("  fi")
	p("  restart_old")
	for i, j := range jobs.disable {
		p("  %s", j.restoreCmd(i))
	}
	p("  # Keep every record until all of it is back, or a second rollback would not know what is missing.")
	p("  [ \"$bad\" = 0 ] || die 'the old server is not fully restored (see the warnings above). Fix the cause and run rollback-old again'")
	p("  # Forget the cutover and start steps so a second cutover dumps, copies and restores afresh.")
	p("  rm -f \"$STATE/done/cut-\"* \"$STATE/done/start-\"* \"$STATE/stopped-containers\" \"$STATE/manual-disable\" \"$STATE/downtime-start\" \"$STATE/downtime-end\" \"$STATE/checks.tsv\"")
	p("  # The event log only grows: say that these steps are undone, so the page does not show them as done.")
	p("  while IFS=$'\\t' read -r sid sph _; do case \"$sph\" in cutover|start|verify) event reset \"$sid\";; esac; done <\"$STATE/steps.tsv\"")
	p("  log 'old server restored and the copies here are stopped. Nothing points at this server yet.'")
	p("}")
	p("")

	p("checklist() {")
	p("  log '--- what is left for you ---'")
	p("  log '1. Test the copies (they started with DNS still pointing at the old server).'")
	p("  log '2. Switch DNS (A and AAAA records) to this server'\"'\"'s new IPs.'")
	p("  log '3. ./%s enable-jobs   (after testing), then run your backups once and check the result.'", scriptToken)
	p("  if [ -s \"$STATE/manual-disable\" ]; then while IFS= read -r l; do log \"MANUAL: disable on the old server by hand: $l\"; done <\"$STATE/manual-disable\"; fi")
	p("  log '4. Remove the temporary SSH access: delete the key from ~/.ssh/authorized_keys of %s on the old server, then delete the key here.'", safeComment(g.o.OldUser))
	for _, m := range g.manual {
		p("  log %s", q("MANUAL: "+m))
	}
	p("}")
	p("")

	// What this script is going to do, for the page: shown before the person approves the cutover.
	p("plan_manifest() {")
	p("  cat <<'PLAN'")
	line := func(kind, text string) { p("%s\t%s", kind, oneLine(text)) }
	for _, c := range append(g.stopList(false), g.stopList(true)...) {
		line("stop", c)
	}
	for _, pg := range pgs {
		line("dump", pg.Container)
	}
	for _, pr := range g.projs {
		for _, s := range pr.p.StartOrder {
			if pr.running[s] {
				line("start", pr.p.Name+"/"+s)
			}
		}
	}
	if nothing != "" {
		line("warning", nothing)
	}
	for _, m := range g.manual {
		line("manual", m)
	}
	p("PLAN")
	p("}")
	p("")

	p("steps_manifest() {")
	p("  cat <<'MANIFEST'")
	for _, st := range steps {
		p("%s\t%s\t%s", st.id, st.phase, safeComment(st.desc))
	}
	p("MANIFEST")
	p("}")
	p("")
	p(`usage() {
  cat <<'USAGE'
Usage: @@SCRIPT@@ COMMAND [--yes]
  prepare       checks, packages, networks, images        (old server keeps running)
  copy          first copy of folders and volumes         (old server keeps running)
  cutover       stop old apps, dump DBs, final copy, start here, verify
  start         start (and restore databases) here again
  verify        run the verification again
  enable-jobs   install the saved cron jobs / timers here (after testing)
  rollback-old  restart what cutover stopped on the old server
  status        list finished steps
  reset-step ID run a finished step again
Re-running any command resumes where it stopped.
USAGE
}
main() {
  local cmd="${1:-}"; shift || true
  [ "${1:-}" = "--yes" ] && ASSUME_YES=1 && shift
  case "$cmd" in
    status) init_state; status_cmd; return;;
    ""|-h|--help|help) usage; return;;
  esac
  require_root; init_state; acquire_run
  case "$cmd" in
    prepare) phase_prepare;;
    copy) phase_copy;;
    cutover) phase_cutover;;
    start) setup_ssh; phase_start;;
    verify) phase_verify;;
    enable-jobs) enable_jobs;;
    rollback-old) rollback_old;;
    reset-step) reset_step "${1:-}";;
    *) usage; exit 1;;
  esac
}
main "$@"`)

	out := w.String()
	out = strings.ReplaceAll(out, scriptToken, "migrate.sh")
	r := &Result{Script: []byte(out), Manual: g.manual, Notes: g.notes}
	if nothing != "" {
		r.Warnings = append(r.Warnings, nothing)
	}
	return r, nil
}

// scriptToken marks the places where the script's own file name goes. It cannot occur in a value
// from the report, which is validated and quoted, and replacing a plain word would also change
// project paths and container names that contain it.
const scriptToken = "@@SCRIPT@@"

func orDev(v string) string {
	if v == "" {
		return "dev"
	}
	return v
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// oneLine keeps s on one line of a quoted heredoc; the page redacts and escapes it again.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}

// nothingToStart explains why this script would start no app at all although projects are
// selected. A report made without access to Docker looks exactly like that, and every later
// check would pass because there is nothing to check (found in the rehearsal on real VMs).
func (g *gen) nothingToStart() string {
	n := 0
	handled := len(g.projs)
	for _, p := range g.r.ComposeProjects {
		if g.sel[p.ID] {
			n++
		}
	}
	for _, pr := range g.projs {
		if len(pr.running) > 0 {
			n = 0
		}
	}
	if n == 0 {
		return ""
	}
	if handled == 0 {
		return fmt.Sprintf("no app will be started on the new server: Hopover does not start any of the %d selected project(s) itself. The list of work to do by hand says why.", n)
	}
	return fmt.Sprintf("no app will be started on the new server: none of the %d selected project(s) has a running container that Hopover can start here, according to the scan of %s. If your apps are running, that scan is wrong: run sudo hopover scan on the old server again, save the selection and generate a new script.", n, g.r.GeneratedAt)
}

// safeComment strips anything that could end a comment line or hide text.
func safeComment(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 0x20 && r < 0x7f && r != '\'' && r != '"' && r != '`' && r != '$' && r != '\\' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func sortedKeys(m map[string]bool) []string {
	var k []string
	for x := range m {
		k = append(k, x)
	}
	sort.Strings(k)
	return k
}
