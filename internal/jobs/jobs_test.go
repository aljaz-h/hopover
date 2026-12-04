package jobs

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseCrontab(t *testing.T) {
	text := `# comment
SHELL=/bin/sh
MAILTO=root
DB_PASSWORD=hunter2

*/5 * * * * root /usr/bin/foo --bar
@daily root /srv/x.sh
0 3 * * 1-5	backup	cd /srv && ./run.sh >> /var/log/x.log 2>&1
not a cron line at all
61 99 * * bad root /bin/true
@reboot nobody /usr/bin/true
`
	entries, env := ParseCrontab(text, true)
	if !reflect.DeepEqual(env, []string{"SHELL", "MAILTO", "DB_PASSWORD"}) {
		t.Errorf("env names = %v (values must not be returned)", env)
	}
	if len(entries) != 4 {
		t.Fatalf("entries = %+v", entries)
	}
	if e := entries[0]; e.Schedule != "*/5 * * * *" || e.User != "root" || e.Command != "/usr/bin/foo --bar" || e.Line != 6 {
		t.Errorf("entry 0 = %+v", e)
	}
	if e := entries[2]; e.User != "backup" || e.Schedule != "0 3 * * 1-5" || !strings.HasPrefix(e.Command, "cd /srv && ./run.sh") {
		t.Errorf("entry 2 = %+v", e)
	}
	// user crontab: no user column
	user, _ := ParseCrontab("30 2 * * * /usr/local/bin/job.sh\n", false)
	if len(user) != 1 || user[0].User != "" || user[0].Command != "/usr/local/bin/job.sh" {
		t.Errorf("user crontab = %+v", user)
	}
}

func TestAnalyzeScript(t *testing.T) {
	script := `#!/bin/bash
# pg_dump in a comment must not count, nor restic
set -e
export PGPASSWORD=hunter2secret
export OK_TOKEN=$TOKEN_FROM_ENV
DATE=$(date +%F)
docker exec app-db pg_dump -U app app | gzip > /srv/backups/db-$DATE.sql.gz
rclone copy /srv/backups b2:bucket/db
tar -czf "/srv/backups/files-$(date +%F).tar.gz" /srv/data
rsync -a /srv/data/ backup@host.example.com:/backups/data/
borg create /mnt/borg::daily-{now} /srv
mysqldump -uroot -pmysqlsecret db > /tmp/db.sql
curl -u admin:curlsecret https://x.example
restic -r s3:s3.amazonaws.com/bucket backup /srv
RESTIC_REPOSITORY=/srv/restic-repo
`
	a := Analyze(script, "/usr/local/bin/b.sh")
	wantTools := []string{"borg", "curl", "docker", "gzip", "mysqldump", "pg_dump", "rclone", "restic", "rsync", "tar"}
	if !reflect.DeepEqual(a.Tools, wantTools) {
		t.Errorf("tools = %v", a.Tools)
	}
	// pg_dump runs inside the container, so it is not a host dependency
	for _, h := range a.HostTools {
		if h == "pg_dump" {
			t.Errorf("pg_dump inside docker exec counted as host tool: %v", a.HostTools)
		}
	}
	hasHost := func(n string) bool {
		for _, h := range a.HostTools {
			if h == n {
				return true
			}
		}
		return false
	}
	if !hasHost("gzip") || !hasHost("docker") {
		t.Errorf("host tools = %v (gzip after the pipe runs on the host)", a.HostTools)
	}
	if !reflect.DeepEqual(a.Containers, []string{"app-db"}) || !a.Dated {
		t.Errorf("containers=%v dated=%v", a.Containers, a.Dated)
	}
	names := map[string]bool{}
	for _, s := range a.Secrets {
		names[s.Name] = true
		if !s.Inline || !strings.HasPrefix(s.Where, "/usr/local/bin/b.sh:") {
			t.Errorf("secret ref = %+v", s)
		}
	}
	for _, want := range []string{"PGPASSWORD", "-p (mysql password)"} {
		if !names[want] {
			t.Errorf("secret %q not detected: %v", want, names)
		}
	}
	if names["OK_TOKEN"] {
		t.Error("an assignment from another variable is not an inline secret")
	}
	joined := strings.Join(a.Dests, "|")
	for _, want := range []string{"/srv/backups/db-$DATE.sql.gz", "b2:bucket/db", "backup@host.example.com:/backups/data/", "/mnt/borg", "/srv/restic-repo"} {
		if !strings.Contains(joined, want) {
			t.Errorf("destination %q missing in %v", want, a.Dests)
		}
	}
	if !strings.Contains(joined, `/srv/backups/files-$(date +%F).tar.gz`) {
		t.Errorf("tar destination with $(date ...) not captured whole: %v", a.Dests)
	}
	for _, d := range a.Dests {
		for _, secret := range []string{"hunter2secret", "mysqlsecret", "curlsecret"} {
			if strings.Contains(d, secret) {
				t.Errorf("secret in destination %q", d)
			}
		}
	}
	// no secret value is carried anywhere in the analysis
	if strings.Contains(strings.Join(append(a.Tools, a.Containers...), " "), "hunter2secret") {
		t.Error("secret leaked")
	}
}

func TestAnalyzeIgnoresLookalikes(t *testing.T) {
	script := `#!/bin/bash
grep -P 'x' file
PASSED_ON=1
TEST_PASSED=true
case $1 in
  --pass) shift;;
esac
pwd -P
ls -p /tmp
tool --password "$PW_FROM_ENV"
tool --token=$TOKEN
`
	if a := Analyze(script, "/x.sh"); len(a.Secrets) != 0 {
		t.Errorf("false positives: %+v", a.Secrets)
	}
	a := Analyze("tool --password=hunter2secret --api-key abc123def\n", "/x.sh")
	if len(a.Secrets) != 2 || a.Secrets[0].Name != "--password" || a.Secrets[1].Name != "--api-key" {
		t.Errorf("real flags missed: %+v", a.Secrets)
	}
	if got := Analyze("grep -c 'x' f # date +%F\nprintf '%d %Y' 1 2\n", "/x.sh"); got.Dated {
		t.Error("printf formats and comments are not dated output")
	}
}

func TestParseUnit(t *testing.T) {
	u := ParseUnit("[Unit]\nDescription=x\n# c\n[Timer]\nOnCalendar=daily\nOnCalendar=Sun 03:00\n[Service]\nExecStart=\nExecStart=/usr/bin/foo -x\nEnvironment=\"A=1\" B=2\n")
	if !reflect.DeepEqual(u["Timer.OnCalendar"], []string{"daily", "Sun 03:00"}) {
		t.Errorf("OnCalendar = %v", u["Timer.OnCalendar"])
	}
	if !reflect.DeepEqual(u["Service.ExecStart"], []string{"/usr/bin/foo -x"}) {
		t.Errorf("empty assignment must reset the list: %v", u["Service.ExecStart"])
	}
	if !stockTimer("apt-daily") || !stockTimer("logrotate") || stockTimer("my-backup") {
		t.Error("stock timer classification")
	}
}
