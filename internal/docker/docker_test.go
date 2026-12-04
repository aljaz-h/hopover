package docker

import (
	"os"
	"strings"
	"testing"
)

func TestParseContainersKeepsOnlyNamesAndSafeVars(t *testing.T) {
	b, err := os.ReadFile("../../testdata/docker/containers.json")
	if err != nil {
		t.Fatal(err)
	}
	cs, err := ParseContainers(b)
	if err != nil || len(cs) != 8 {
		t.Fatalf("%d containers, err %v", len(cs), err)
	}
	var web, db *Container
	for _, c := range cs {
		switch c.Name {
		case "app1-web-1":
			web = c
		case "app1-db-1":
			db = c
		}
	}
	if web.Name != "app1-web-1" || !web.Running || web.RestartPolicy != "unless-stopped" || web.Health != "healthy" || len(web.Mounts) != 2 {
		t.Errorf("web = %+v", web)
	}
	if strings.Join(web.EnvKeys, ",") != "DB_HOST,DB_PASSWORD,PATH,SECRET_KEY" {
		t.Errorf("env keys = %v", web.EnvKeys)
	}
	if len(web.SafeEnv) != 0 {
		t.Errorf("no safe env expected on web: %v", web.SafeEnv)
	}
	if db.SafeEnv["PG_VERSION"] != "16.4-1.pgdg120+1" || db.SafeEnv["PG_MAJOR"] != "16" || len(db.SafeEnv) != 2 {
		t.Errorf("safe env = %v (POSTGRES_PASSWORD must not be among them)", db.SafeEnv)
	}
	if web.Ports[0] != "8080:80/tcp" {
		t.Errorf("ports = %v", web.Ports)
	}
	// scrubbed views
	if c := web.Command(); !strings.Contains(c, "--token=***") || strings.Contains(c, "CanaryTokenXYZ") {
		t.Errorf("command = %q", c)
	}
	if h := web.HealthcheckText(); !strings.Contains(h, "admin:***") || strings.Contains(h, "CanaryPw") {
		t.Errorf("healthcheck = %q", h)
	}
	l := web.SafeLabels()
	if l["traefik.http.middlewares.auth.basicauth.users"] != "[REDACTED]" || l["org.example.contact"] != "ops@example.com" {
		t.Errorf("labels = %v", l)
	}
	for k := range l {
		if strings.HasPrefix(k, "com.docker.compose.") {
			t.Errorf("compose bookkeeping label %s should not be repeated", k)
		}
	}
}

func TestParseOthers(t *testing.T) {
	read := func(n string) []byte {
		b, err := os.ReadFile("../../testdata/docker/" + n)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	imgs, err := ParseImages(read("images.json"))
	if err != nil || len(imgs) != 7 {
		t.Fatalf("images %d %v", len(imgs), err)
	}
	for _, im := range imgs {
		if im.ID == "" || !strings.HasPrefix(im.ID, "sha256:") {
			t.Errorf("image %+v", im)
		}
		if strings.Contains(im.Version, "Canary") {
			t.Error("image env leaked into the model")
		}
	}
	vs, err := ParseVolumes(read("volumes.json"))
	if err != nil || len(vs) != 5 || vs[0].Mountpoint == "" {
		t.Errorf("volumes %d %v", len(vs), err)
	}
	ns, err := ParseNetworks(read("networks.json"))
	if err != nil || len(ns) != 3 || len(ns[2].Subnets) != 2 || !ns[2].IPv6 {
		t.Errorf("networks %+v %v", ns, err)
	}
	if _, err := ParseContainers([]byte("not json")); err == nil {
		t.Error("garbage accepted")
	}
	if got := SecretKeys([]string{"PATH", "DB_PASSWORD", "API_KEY", "TAG"}); strings.Join(got, ",") != "DB_PASSWORD,API_KEY" {
		t.Errorf("SecretKeys = %v", got)
	}
}
