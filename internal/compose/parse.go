// Package compose reads Docker Compose projects: it finds them from running
// containers' labels and on disk, parses their files, and merges both views.
package compose

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/aljaz-h/hopover/internal/redact"
)

type BuildSpec struct{ Context, Dockerfile string }

type VolSpec struct {
	Type     string // bind | volume | tmpfs
	Source   string
	Target   string
	ReadOnly bool
}

type EnvFileRef struct {
	Path     string
	Required bool
}

type Svc struct {
	Image         string
	Build         *BuildSpec
	ContainerName string
	DependsOn     []string
	Volumes       []VolSpec
	Networks      []string
	EnvFiles      []EnvFileRef
	EnvKeys       []string // names only; values are discarded while parsing
	Ports         []string
	Profiles      []string
	NetworkMode   string
	Privileged    bool
}

type TopVol struct {
	Name     string
	External bool
}

type TopNet struct {
	Name     string
	External bool
}

type File struct {
	Name       string
	Services   map[string]*Svc
	Volumes    map[string]TopVol
	Networks   map[string]TopNet
	HasInclude bool
	HasExtends bool
}

// Parse reads one compose file. It is deliberately tolerant: unknown fields
// are ignored and nothing is interpolated.
func Parse(b []byte) (*File, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	f := &File{Services: map[string]*Svc{}, Volumes: map[string]TopVol{}, Networks: map[string]TopNet{}}
	f.Name = str(doc["name"])
	_, f.HasInclude = doc["include"]
	for name, raw := range asMap(doc["services"]) {
		m := asMap(raw)
		s := &Svc{Image: str(m["image"]), ContainerName: str(m["container_name"]), NetworkMode: str(m["network_mode"])}
		if _, ok := m["extends"]; ok {
			f.HasExtends = true
		}
		s.Privileged, _ = m["privileged"].(bool)
		switch bv := m["build"].(type) {
		case string:
			s.Build = &BuildSpec{Context: bv}
		case map[string]any:
			s.Build = &BuildSpec{Context: orDefault(str(bv["context"]), "."), Dockerfile: str(bv["dockerfile"])}
		}
		s.DependsOn = keysOrList(m["depends_on"])
		s.Networks = keysOrList(m["networks"])
		s.Profiles = strList(m["profiles"])
		s.EnvKeys = envKeys(m["environment"])
		s.EnvFiles = envFiles(m["env_file"])
		for _, p := range asList(m["ports"]) {
			switch pv := p.(type) {
			case map[string]any:
				s.Ports = append(s.Ports, fmt.Sprintf("%v:%v/%s", pv["published"], pv["target"], orDefault(str(pv["protocol"]), "tcp")))
			default:
				s.Ports = append(s.Ports, fmt.Sprint(pv))
			}
		}
		for _, v := range asList(m["volumes"]) {
			if vs, ok := volSpec(v); ok {
				s.Volumes = append(s.Volumes, vs)
			}
		}
		f.Services[name] = s
	}
	for name, raw := range asMap(doc["volumes"]) {
		m := asMap(raw)
		tv := TopVol{Name: str(m["name"])}
		tv.External = isExternal(m["external"])
		if em := asMap(m["external"]); str(em["name"]) != "" {
			tv.Name = str(em["name"])
		}
		f.Volumes[name] = tv
	}
	for name, raw := range asMap(doc["networks"]) {
		m := asMap(raw)
		tn := TopNet{Name: str(m["name"])}
		tn.External = isExternal(m["external"])
		if em := asMap(m["external"]); str(em["name"]) != "" {
			tn.Name = str(em["name"])
		}
		f.Networks[name] = tn
	}
	return f, nil
}

func isExternal(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case map[string]any:
		return true
	}
	return false
}

func volSpec(v any) (VolSpec, bool) {
	switch x := v.(type) {
	case string:
		parts := strings.Split(x, ":")
		switch len(parts) {
		case 1:
			return VolSpec{Type: "volume", Target: parts[0]}, true // anonymous
		default:
			vs := VolSpec{Source: parts[0], Target: parts[1]}
			if len(parts) > 2 {
				for _, o := range strings.Split(parts[2], ",") {
					if o == "ro" {
						vs.ReadOnly = true
					}
				}
			}
			if strings.HasPrefix(vs.Source, "/") || strings.HasPrefix(vs.Source, ".") || strings.HasPrefix(vs.Source, "~") || strings.HasPrefix(vs.Source, "$") && strings.Contains(vs.Source, "/") {
				vs.Type = "bind"
			} else {
				vs.Type = "volume"
			}
			return vs, true
		}
	case map[string]any:
		vs := VolSpec{Type: orDefault(str(x["type"]), "volume"), Source: str(x["source"]), Target: str(x["target"])}
		vs.ReadOnly, _ = x["read_only"].(bool)
		return vs, vs.Target != ""
	}
	return VolSpec{}, false
}

func envFiles(v any) []EnvFileRef {
	var out []EnvFileRef
	switch x := v.(type) {
	case string:
		out = append(out, EnvFileRef{Path: x, Required: true})
	case []any:
		for _, e := range x {
			switch ev := e.(type) {
			case string:
				out = append(out, EnvFileRef{Path: ev, Required: true})
			case map[string]any:
				req := true
				if b, ok := ev["required"].(bool); ok {
					req = b
				}
				out = append(out, EnvFileRef{Path: str(ev["path"]), Required: req})
			}
		}
	}
	return out
}

// envKeys returns variable names from an environment: block. Values are
// dropped here and never stored.
func envKeys(v any) []string {
	var out []string
	switch x := v.(type) {
	case map[string]any:
		for k := range x {
			out = append(out, k)
		}
	case []any:
		for _, e := range x {
			k, _, _ := strings.Cut(fmt.Sprint(e), "=")
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func keysOrList(v any) []string {
	var out []string
	switch x := v.(type) {
	case map[string]any:
		for k := range x {
			out = append(out, k)
		}
	case []any:
		for _, e := range x {
			out = append(out, fmt.Sprint(e))
		}
	}
	sort.Strings(out)
	return out
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}
func asList(v any) []any { l, _ := v.([]any); return l }
func strList(v any) []string {
	var out []string
	for _, e := range asList(v) {
		out = append(out, fmt.Sprint(e))
	}
	return out
}
func str(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// Merge applies an override file on top of base, approximating Compose's
// merge rules (scalars replace, lists append). It is an approximation; the
// authoritative merge is `docker compose config`, which Hopover does not run
// because its output contains secrets.
func Merge(base, over *File) {
	if over.Name != "" {
		base.Name = over.Name
	}
	base.HasInclude = base.HasInclude || over.HasInclude
	base.HasExtends = base.HasExtends || over.HasExtends
	for k, v := range over.Volumes {
		base.Volumes[k] = v
	}
	for k, v := range over.Networks {
		base.Networks[k] = v
	}
	for name, o := range over.Services {
		b := base.Services[name]
		if b == nil {
			base.Services[name] = o
			continue
		}
		if o.Image != "" {
			b.Image = o.Image
		}
		if o.Build != nil {
			b.Build = o.Build
		}
		if o.ContainerName != "" {
			b.ContainerName = o.ContainerName
		}
		if o.NetworkMode != "" {
			b.NetworkMode = o.NetworkMode
		}
		b.Privileged = b.Privileged || o.Privileged
		b.DependsOn = union(b.DependsOn, o.DependsOn)
		b.Networks = union(b.Networks, o.Networks)
		b.Profiles = union(b.Profiles, o.Profiles)
		b.EnvKeys = union(b.EnvKeys, o.EnvKeys)
		b.Ports = union(b.Ports, o.Ports)
		b.EnvFiles = append(b.EnvFiles, o.EnvFiles...)
		for _, v := range o.Volumes { // compose merges volumes by target
			replaced := false
			for i := range b.Volumes {
				if b.Volumes[i].Target == v.Target {
					b.Volumes[i], replaced = v, true
				}
			}
			if !replaced {
				b.Volumes = append(b.Volumes, v)
			}
		}
	}
}

func union(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range append(append([]string{}, a...), b...) {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// ---- .env files and interpolation -------------------------------------------

var reEnvKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

// ParseEnv returns every variable name in an env file, and the values of the
// non-secret ones (kept in memory only, to resolve ${VAR} in compose paths
// and image tags; never reported).
func ParseEnv(b []byte) (keys []string, vars map[string]string) {
	vars = map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || !reEnvKey.MatchString(k) {
			continue
		}
		keys = append(keys, k)
		if redact.SensitiveKey(k) {
			continue
		}
		v = strings.TrimSpace(v)
		switch {
		case strings.HasPrefix(v, `"`) && strings.Count(v, `"`) >= 2:
			v = v[1 : 1+strings.Index(v[1:], `"`)]
		case strings.HasPrefix(v, `'`) && strings.Count(v, `'`) >= 2:
			v = v[1 : 1+strings.Index(v[1:], `'`)]
		default:
			if i := strings.Index(v, " #"); i >= 0 {
				v = strings.TrimSpace(v[:i])
			}
		}
		vars[k] = v
	}
	sort.Strings(keys)
	return keys, vars
}

var reVar = regexp.MustCompile(`\$(\$|[A-Za-z_][A-Za-z0-9_]*|\{[A-Za-z_][A-Za-z0-9_]*(?::?[-?+][^}]*)?\})`)

// Expand resolves $VAR and ${VAR[:-default]} from vars. unresolved is true
// if any variable had no value; the text is then left partly unexpanded.
func Expand(s string, vars map[string]string) (out string, unresolved bool) {
	out = reVar.ReplaceAllStringFunc(s, func(m string) string {
		if m == "$$" {
			return "$"
		}
		body := strings.Trim(m[1:], "{}")
		name, def, hasDef := body, "", false
		for _, sep := range []string{":-", "-"} {
			if i := strings.Index(body, sep); i > 0 {
				name, def, hasDef = body[:i], body[i+len(sep):], true
				break
			}
		}
		if v, ok := vars[name]; ok && v != "" {
			return v
		}
		if hasDef {
			return def
		}
		unresolved = true
		return m
	})
	return out, unresolved
}

// ProjectName normalizes a directory name the way Compose does.
func ProjectName(dir string) string {
	n := strings.ToLower(path.Base(dir))
	n = regexp.MustCompile(`[^a-z0-9_-]`).ReplaceAllString(n, "")
	return strings.TrimLeft(n, "_-")
}
