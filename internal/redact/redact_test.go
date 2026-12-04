package redact

import (
	"errors"
	"strings"
	"testing"
)

func TestTextScrubsCommonSecretShapes(t *testing.T) {
	cases := map[string]string{
		"postgres://app:hunter2secret@db:5432/app":                   "postgres://app:***@db:5432/app",
		"pg_dump --password=hunter2secret app":                       "pg_dump --password=*** app",
		"mytool --api-key abc123def456ghi":                           "mytool --api-key ***",
		"redis-server --requirepass SuperSecret123":                  "redis-server --requirepass ***",
		"PGPASSWORD=hunter2secret pg_dump app":                       "PGPASSWORD=*** pg_dump app",
		`export AWS_SECRET_ACCESS_KEY="abc/def+ghi123"`:              "export AWS_SECRET_ACCESS_KEY=***",
		"curl -u admin:hunter2secret http://x/":                      "curl -u admin:*** http://x/",
		"curl -H 'Authorization: Bearer abcdefgh12345678' http://x/": "curl -H 'Authorization: Bearer ***' http://x/",
		"sshpass -p hunter2secret ssh host":                          "sshpass -p *** ssh host",
		"mysqldump -uroot -phunter2secret db":                        "mysqldump -uroot -p*** db",
		"gunicorn --bind 0.0.0.0:80":                                 "gunicorn --bind 0.0.0.0:80",
		"/usr/local/bin/backup.sh >> /var/log/b.log":                 "/usr/local/bin/backup.sh >> /var/log/b.log",
		"ghp_" + strings.Repeat("a", 36):                             Redacted,
		"AKIAIOSFODNN7EXAMPLE":                                       Redacted,
	}
	for in, want := range cases {
		got := Text(in)
		if got != want {
			t.Errorf("Text(%q)\n got  %q\n want %q", in, got, want)
		}
		if Text(got) != got {
			t.Errorf("Text is not idempotent for %q", in)
		}
	}
}

func TestPrivateKeyBlockIsRemoved(t *testing.T) {
	in := "x\n-----BEGIN OPENSSH PRIVATE KEY-----\nAAAAB3Nza\n-----END OPENSSH PRIVATE KEY-----\ny"
	if got := Text(in); strings.Contains(got, "AAAAB3") || !strings.Contains(got, Redacted) {
		t.Errorf("got %q", got)
	}
}

func TestSensitiveKeyAndKV(t *testing.T) {
	for _, k := range []string{"DB_PASSWORD", "api_key", "traefik.http.middlewares.a.basicauth.users", "SECRET_KEY", "GITHUB_TOKEN", "auth", "X-Authorization"} {
		if !SensitiveKey(k) {
			t.Errorf("%q should be sensitive", k)
		}
		if KV(k, "value") != Redacted {
			t.Errorf("KV(%q) not redacted", k)
		}
	}
	for _, k := range []string{"org.opencontainers.image.authors", "com.example.team", "PATH", "TAG", "DATA_DIR", "HOSTNAME"} {
		if SensitiveKey(k) {
			t.Errorf("%q should not be sensitive", k)
		}
	}
	if got := KV("some.label", "postgres://u:pw12345@h/db"); got != "postgres://u:***@h/db" {
		t.Errorf("KV value scrub: %q", got)
	}
}

type sample struct {
	ID      string            `json:"id"`
	Digest  string            `json:"digest"`
	Commit  string            `json:"git_commit"`
	Command string            `json:"command"`
	Name    string            `json:"name"`
	Labels  map[string]string `json:"labels"`
	List    []string          `json:"list"`
	Inner   struct {
		Path string `json:"path"`
	} `json:"inner"`
	Volumes []string `json:"volumes"`
}

func TestSanitizeRedactsHighEntropyButNotSafeFields(t *testing.T) {
	random := "Zx9Qp3Lm7Vb2Nc8Tr5Yw1Kd4Hf6Gj0SaE"
	hexSecret := "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
	s := sample{
		ID:      "sha256:" + hexSecret,
		Digest:  "registry/app@sha256:" + hexSecret,
		Commit:  "0123456789abcdef0123456789abcdef01234567",
		Command: "run --flag " + random,
		Name:    "my-service-prod",
		Labels:  map[string]string{"a": random, "b": "fine", "c": "build 1234567890"},
		List:    []string{"ok", "key=" + hexSecret},
		Volumes: []string{"volume:" + hexSecret},
	}
	s.Inner.Path = "/var/lib/docker/volumes/" + hexSecret + "/_data"
	hits, err := Sanitize(&s)
	if err != nil {
		t.Fatal(err)
	}
	if s.ID == Redacted || s.Digest == Redacted || s.Commit == Redacted {
		t.Errorf("safe fields (id, digest, commit) were redacted: %+v", s)
	}
	if s.Inner.Path == Redacted || s.Volumes[0] == Redacted {
		t.Errorf("anonymous volume names/paths must be exempt: %+v", s)
	}
	if s.Command != Redacted || s.Labels["a"] != Redacted || s.List[1] != Redacted {
		t.Errorf("high-entropy values kept: %+v", s)
	}
	if s.Name != "my-service-prod" || s.Labels["b"] != "fine" || s.Labels["c"] != "build 1234567890" || s.List[0] != "ok" {
		t.Errorf("harmless values changed: %+v", s)
	}
	if len(hits) != 3 {
		t.Errorf("hits = %+v", hits)
	}
	for _, h := range hits {
		if strings.Contains(h.Path, random) || strings.Contains(h.Reason, random) {
			t.Errorf("hit leaks the value: %+v", h)
		}
	}
}

func TestSanitizeFailsOnKnownPatterns(t *testing.T) {
	for name, v := range map[string]string{
		"github token": "see ghp_" + strings.Repeat("b", 36),
		"url password": "postgres://u:realpassword@db/x",
		"private key":  "-----BEGIN RSA PRIVATE KEY-----",
		"assignment":   "DB_PASSWORD=hunter2secret",
		"aws":          "AKIAIOSFODNN7EXAMPLE",
		"jwt":          "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U",
	} {
		s := sample{Command: v}
		_, err := Sanitize(&s)
		var se *SecretError
		if !errors.As(err, &se) || len(se.Findings) == 0 {
			t.Errorf("%s: expected a SecretError, got %v", name, err)
			continue
		}
		if strings.Contains(err.Error(), v) {
			t.Errorf("%s: the error message contains the secret", name)
		}
	}
	// masked values are fine
	ok := sample{Command: "PGPASSWORD=*** postgres://u:***@h/db --token=***"}
	if _, err := Sanitize(&ok); err != nil {
		t.Errorf("masked value rejected: %v", err)
	}
}

func TestEntropy(t *testing.T) {
	if Entropy("aaaaaaaa") != 0 || Entropy("") != 0 {
		t.Error("entropy of constants")
	}
	if e := Entropy("abcdefgh"); e < 2.99 || e > 3.01 {
		t.Errorf("entropy = %f", e)
	}
	for _, s := range []string{"ghcr.io/linuxserver/sonarr:4.0.9.2244-ls264", "docker-compose.production.override.yml", "com.docker.compose.project.working_dir", "backup-2026-11-30T10:15:00.sql.gz"} {
		if HighEntropy(s, false) {
			t.Errorf("false positive: %s", s)
		}
	}
}

func TestHighEntropyIgnoresFileNames(t *testing.T) {
	for _, s := range []string{
		"/opt/google-cloud-sdk/.install/bundled-python3-unix-linux-x86_64.manifest",
		"/root/.claude/shell-snapshots/snapshot-bash-1796376435878-zviqee.sh",
	} {
		if HighEntropy(s, false) {
			t.Errorf("file name flagged as secret: %s", s)
		}
	}
	if !HighEntropy("token=Zk9xQ2vB7Lr0TnW4yUe8Hp3Js6Md1AfG", false) {
		t.Error("random token not flagged")
	}
}
