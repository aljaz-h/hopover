package compose

import (
	"reflect"
	"strings"
	"testing"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/host"
)

const sample = `
name: demo
x-common: &common
  restart: unless-stopped
services:
  web:
    <<: *common
    image: "ghcr.io/x/web:${TAG:-latest}"
    build:
      context: ./web
      dockerfile: Dockerfile.prod
    depends_on:
      db:
        condition: service_healthy
      cache: {condition: service_started}
    env_file:
      - .env
      - path: ./extra.env
        required: false
    environment:
      - API_TOKEN=supersecretvalue
      - PLAIN
    ports:
      - "8080:80"
      - target: 443
        published: 8443
    volumes:
      - ./data:/app/data:ro
      - named:/var/lib/x
      - /anon
      - ${DATA_DIR}/media:/media
      - type: bind
        source: /srv/shared
        target: /shared
        read_only: true
      - type: tmpfs
        target: /run
    networks: [front, back]
    profiles: [debug]
    privileged: true
  db:
    image: postgres:16
    environment:
      POSTGRES_PASSWORD: dontstoreme
volumes:
  named:
    name: custom_named
  ext:
    external: true
networks:
  front:
  back:
    external: true
    name: shared_back
include:
  - other.yml
`

func TestParse(t *testing.T) {
	f, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if f.Name != "demo" || !f.HasInclude {
		t.Errorf("file = %+v", f)
	}
	w := f.Services["web"]
	if w.Image != "ghcr.io/x/web:${TAG:-latest}" || w.Build.Context != "./web" || w.Build.Dockerfile != "Dockerfile.prod" || !w.Privileged {
		t.Errorf("web = %+v", w)
	}
	if !reflect.DeepEqual(w.DependsOn, []string{"cache", "db"}) || !reflect.DeepEqual(w.Networks, []string{"back", "front"}) || !reflect.DeepEqual(w.Profiles, []string{"debug"}) {
		t.Errorf("lists: %+v", w)
	}
	if !reflect.DeepEqual(w.EnvKeys, []string{"API_TOKEN", "PLAIN"}) {
		t.Errorf("env keys = %v", w.EnvKeys)
	}
	if len(w.EnvFiles) != 2 || !w.EnvFiles[0].Required || w.EnvFiles[1].Required || w.EnvFiles[1].Path != "./extra.env" {
		t.Errorf("env files = %+v", w.EnvFiles)
	}
	if !reflect.DeepEqual(w.Ports, []string{"8080:80", "8443:443/tcp"}) {
		t.Errorf("ports = %v", w.Ports)
	}
	want := []VolSpec{
		{"bind", "./data", "/app/data", true},
		{"volume", "named", "/var/lib/x", false},
		{"volume", "", "/anon", false},
		{"bind", "${DATA_DIR}/media", "/media", false},
		{"bind", "/srv/shared", "/shared", true},
		{"tmpfs", "", "/run", false},
	}
	if !reflect.DeepEqual(w.Volumes, want) {
		t.Errorf("volumes:\n got %+v\nwant %+v", w.Volumes, want)
	}
	if f.Volumes["named"].Name != "custom_named" || !f.Volumes["ext"].External || !f.Networks["back"].External || f.Networks["back"].Name != "shared_back" {
		t.Errorf("top level: %+v %+v", f.Volumes, f.Networks)
	}
	// values of environment entries are not retained anywhere
	if strings.Contains(strings.Join(append(w.EnvKeys, f.Services["db"].EnvKeys...), " "), "dontstoreme") {
		t.Error("env value retained")
	}
}

func TestMerge(t *testing.T) {
	base, _ := Parse([]byte("services:\n  web:\n    image: a:1\n    environment: [A=1]\n    volumes: ['./x:/x', './y:/y']\n    ports: ['80:80']\n"))
	over, _ := Parse([]byte("services:\n  web:\n    image: a:2\n    environment: [B=2]\n    volumes: ['./z:/y']\n  extra:\n    image: e\n"))
	Merge(base, over)
	w := base.Services["web"]
	if w.Image != "a:2" || !reflect.DeepEqual(w.EnvKeys, []string{"A", "B"}) || len(w.Volumes) != 2 || w.Volumes[1].Source != "./z" || !reflect.DeepEqual(w.Ports, []string{"80:80"}) {
		t.Errorf("merged web = %+v", w)
	}
	if base.Services["extra"] == nil {
		t.Error("service from override missing")
	}
}

func TestParseEnvKeepsNoSecretValues(t *testing.T) {
	keys, vars := ParseEnv([]byte("# c\nTAG=1.2.3\nexport DATA_DIR='/srv/data'\nDB_PASSWORD=hunter2\nAPI_KEY=\"abc\"\nPATHY=/x # comment\nbad line\n=x\nEMPTY=\n"))
	if !reflect.DeepEqual(keys, []string{"API_KEY", "DATA_DIR", "DB_PASSWORD", "EMPTY", "PATHY", "TAG"}) {
		t.Errorf("keys = %v", keys)
	}
	if vars["TAG"] != "1.2.3" || vars["DATA_DIR"] != "/srv/data" || vars["PATHY"] != "/x" {
		t.Errorf("vars = %v", vars)
	}
	if _, ok := vars["DB_PASSWORD"]; ok {
		t.Error("secret value kept in memory for interpolation")
	}
	if _, ok := vars["API_KEY"]; ok {
		t.Error("secret value kept in memory for interpolation")
	}
}

func TestExpand(t *testing.T) {
	vars := map[string]string{"TAG": "1.2", "DIR": "/srv"}
	cases := []struct {
		in, out string
		unres   bool
	}{
		{"img:${TAG}", "img:1.2", false},
		{"img:$TAG", "img:1.2", false},
		{"${DIR}/data", "/srv/data", false},
		{"img:${MISSING:-latest}", "img:latest", false},
		{"img:${MISSING-fallback}", "img:fallback", false},
		{"price $$5", "price $5", false},
		{"${NOPE}/x", "${NOPE}/x", true},
		{"plain", "plain", false},
	}
	for _, c := range cases {
		out, un := Expand(c.in, vars)
		if out != c.out || un != c.unres {
			t.Errorf("Expand(%q) = %q,%v want %q,%v", c.in, out, un, c.out, c.unres)
		}
	}
}

func TestProjectNameAndHelpers(t *testing.T) {
	if got := ProjectName("/srv/My App.v2"); got != "myappv2" {
		t.Errorf("ProjectName = %q", got)
	}
	if got := networkFullName("default", "app", &File{Networks: map[string]TopNet{}}); got != "app_default" {
		t.Errorf("network name = %q", got)
	}
	f := &File{Networks: map[string]TopNet{"ext": {External: true}, "named": {Name: "custom"}}, Volumes: map[string]TopVol{"v": {Name: "vv"}, "e": {External: true}}}
	if networkFullName("ext", "app", f) != "ext" || networkFullName("named", "app", f) != "custom" ||
		volumeFullName("v", "app", f) != "vv" || volumeFullName("e", "app", f) != "e" || volumeFullName("plain", "app", f) != "app_plain" {
		t.Error("resource name resolution")
	}
}

func TestStartOrder(t *testing.T) {
	fsys, _ := host.NewFS(t.TempDir())
	env := collect.New(fsys, host.DeniedRunner{}, collect.DefaultOptions(), nil)
	got := startOrder(map[string][]string{"web": {"api", "db"}, "api": {"db", "cache"}, "db": nil, "cache": nil}, env, "p")
	if strings.Join(got, ",") != "cache,db,api,web" {
		t.Errorf("order = %v", got)
	}
	got = startOrder(map[string][]string{"a": {"b"}, "b": {"a"}, "c": nil}, env, "p")
	if len(got) != 3 || got[0] != "c" {
		t.Errorf("cycle order = %v", got)
	}
	warned := false
	for _, a := range env.Attn {
		warned = warned || strings.Contains(a.Message, "circular")
	}
	if !warned {
		t.Error("cycle not reported")
	}
}

func TestGitHead(t *testing.T) {
	fsys, root := func() (*host.FS, string) { f, _ := host.NewFS(t.TempDir()); return f, f.Root() }()
	env := collect.New(fsys, host.DeniedRunner{}, collect.DefaultOptions(), nil)
	write := func(p, c string) {
		t.Helper()
		if err := mkfile(root+p, c); err != nil {
			t.Fatal(err)
		}
	}
	const c1 = "0123456789abcdef0123456789abcdef01234567"
	const c2 = "89abcdef0123456789abcdef0123456789abcdef"
	write("/p/a/.git/HEAD", "ref: refs/heads/feature/x\n")
	write("/p/a/.git/refs/heads/feature/x", c1+"\n")
	write("/p/b/.git/HEAD", "ref: refs/heads/main\n")
	write("/p/b/.git/packed-refs", "# pack-refs\n"+c2+" refs/heads/main\n")
	write("/p/c/.git/HEAD", c1+"\n")
	write("/p/d/.git/HEAD", "ref: refs/heads/main\n")
	write("/p/e/.git/HEAD", "ref: refs/heads/main\n")
	write("/p/e/.git/refs/heads/main", "not a commit\n")
	write("/p/a/sub/dir/.keep", "")
	for dir, want := range map[string][3]string{
		"/p/a/sub/dir": {"feature/x", c1, "true"}, // found by walking up
		"/p/b":         {"main", c2, "true"},      // from packed-refs
		"/p/c":         {"(detached)", c1, "true"},
		"/p/d":         {"main", "", "true"}, // branch known, ref file missing
		"/p/e":         {"main", "", "true"}, // garbage is never reported as a commit
		"/nowhere":     {"", "", "false"},
	} {
		b, c, ok := GitHead(env, dir)
		if b != want[0] || c != want[1] || (want[2] == "true") != ok {
			t.Errorf("GitHead(%s) = %q %q %v, want %v", dir, b, c, ok, want)
		}
	}
}
