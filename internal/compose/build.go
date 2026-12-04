package compose

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/docker"
	"github.com/aljaz-h/hopover/internal/inventory"
	"github.com/aljaz-h/hopover/internal/redact"
	"github.com/aljaz-h/hopover/internal/report"
)

// Result is everything the compose layer learned.
type Result struct {
	Projects  []report.ComposeProject
	Unmanaged []report.UnmanagedContainer
	// VolumeUse maps a docker volume name to "project/service" users.
	VolumeUse map[string][]string
	// Declared maps a volume name to the project that declares it in compose
	// files (whether or not that project is running).
	Declared map[string]string
}

type proj struct {
	name, dir, readDir string // readDir differs from dir for Portainer stacks
	byLabel, onDisk    bool
	containers         []*docker.Container
	labelFiles         []string
	diskFiles          map[string]bool
	portainer          bool
	swarm              bool
}

const maxComposeBytes = 1 << 20

var (
	reBaseName     = regexp.MustCompile(`^(docker-)?compose\.ya?ml$`)
	rePortainerDir = regexp.MustCompile(`^/data/compose/\d+(/|$)`)
	rePortainerImg = regexp.MustCompile(`(^|/)portainer(-ce|-ee)?(:|@|$)|(^|/)portainer/portainer`)
	noiseEnv       = map[string]bool{"PATH": true, "HOME": true, "HOSTNAME": true, "TERM": true, "LANG": true, "LC_ALL": true, "PWD": true, "SHLVL": true, "_": true}
)

var basePrecedence = []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"}
var overridePrecedence = []string{"compose.override.yaml", "compose.override.yml", "docker-compose.override.yaml", "docker-compose.override.yml"}

// Build assembles projects and unmanaged containers.
func Build(ctx context.Context, env *collect.Env, snap *docker.Snapshot, inv *inventory.Found) *Result {
	res := &Result{VolumeUse: map[string][]string{}, Declared: map[string]string{}}

	// Where Portainer keeps its stack files on the host.
	portainerData := ""
	for _, c := range snap.Containers {
		if rePortainerImg.MatchString(c.ImageRef) {
			for _, m := range c.Mounts {
				if m.Destination == "/data" {
					portainerData = m.Source
				}
			}
		}
	}

	projects := map[string]*proj{} // by cleaned working dir, or "name:<n>" without one
	var order []string
	get := func(key string) *proj {
		p := projects[key]
		if p == nil {
			p = &proj{diskFiles: map[string]bool{}}
			projects[key] = p
			order = append(order, key)
		}
		return p
	}

	for _, c := range snap.Containers {
		pn := c.Labels["com.docker.compose.project"]
		if pn == "" {
			res.Unmanaged = append(res.Unmanaged, unmanaged(ctx, env, snap, c, res))
			continue
		}
		wd := c.Labels["com.docker.compose.project.working_dir"]
		key := "name:" + pn
		if wd != "" {
			key = path.Clean(wd)
		}
		p := get(key)
		p.name, p.dir, p.byLabel = pn, wd, true
		p.containers = append(p.containers, c)
		if cf := c.Labels["com.docker.compose.project.config_files"]; cf != "" && len(p.labelFiles) == 0 {
			p.labelFiles = strings.Split(cf, ",")
		}
		for k := range c.Labels {
			if strings.HasPrefix(k, "io.portainer.") {
				p.portainer = true
			}
		}
		if rePortainerDir.MatchString(wd) {
			p.portainer = true
		}
		if c.Labels["com.docker.stack.namespace"] != "" {
			p.swarm = true
		}
	}
	// Translate Portainer's in-container paths to host paths.
	for _, p := range projects {
		p.readDir = p.dir
		if rePortainerDir.MatchString(p.dir) && portainerData != "" {
			p.readDir = path.Join(portainerData, strings.TrimPrefix(p.dir, "/data"))
		}
	}

	// Disk discovery: group compose files by directory.
	byDir := map[string][]string{}
	for p := range inv.Compose {
		byDir[path.Dir(p)] = append(byDir[path.Dir(p)], p)
	}
	for dir, files := range byDir {
		hasBase := false
		for _, f := range files {
			if reBaseName.MatchString(path.Base(f)) {
				hasBase = true
			}
		}
		if !hasBase {
			continue
		}
		var p *proj
		for _, cand := range projects {
			if cand.dir == dir || cand.readDir == dir {
				p = cand
			}
		}
		if p == nil {
			p = get(dir)
			p.dir, p.readDir = dir, dir
		}
		p.onDisk = true
		for _, f := range files {
			p.diskFiles[f] = true
		}
	}

	keys := append([]string(nil), order...)
	sort.Strings(keys)
	used := map[string]int{}
	var built []*report.ComposeProject
	for _, k := range keys {
		cp := buildProject(ctx, env, snap, projects[k], res)
		used[cp.Name]++
		if used[cp.Name] > 1 {
			cp.ID = "project:" + cp.Name + "@" + cp.WorkingDir
		}
		built = append(built, cp)
	}
	for _, cp := range built {
		res.Projects = append(res.Projects, *cp)
	}
	sort.Slice(res.Projects, func(i, j int) bool { return res.Projects[i].ID < res.Projects[j].ID })
	sort.Slice(res.Unmanaged, func(i, j int) bool { return res.Unmanaged[i].Name < res.Unmanaged[j].Name })
	for k := range res.VolumeUse {
		sort.Strings(res.VolumeUse[k])
	}
	return res
}

func buildProject(ctx context.Context, env *collect.Env, snap *docker.Snapshot, p *proj, res *Result) *report.ComposeProject {
	cp := &report.ComposeProject{WorkingDir: p.dir, ManagedBy: "compose"}
	if p.byLabel {
		cp.Discovered = append(cp.Discovered, "docker-labels")
	}
	if p.onDisk {
		cp.Discovered = append(cp.Discovered, "filesystem")
	}
	if p.portainer {
		cp.ManagedBy = "portainer"
		cp.Notes = append(cp.Notes, "Managed by Portainer: stack files and variables live in Portainer's data volume. Recreate the stack in Portainer on the new server, or migrate Portainer's data; Hopover does not move it automatically.")
		env.Warn("portainer", p.name, "compose project is managed by Portainer; flagged for manual attention")
	}
	if p.swarm {
		cp.Notes = append(cp.Notes, "Docker Swarm stack: not supported by Hopover, migrate manually.")
		env.Warn("swarm", p.name, "Docker Swarm stack; flagged for manual attention")
	}
	dir := p.readDir

	// ---- files -------------------------------------------------------------
	type src struct {
		path, role string
		active     bool
	}
	var srcs []src
	if len(p.labelFiles) > 0 {
		for i, f := range p.labelFiles {
			if p.readDir != p.dir {
				f = path.Join(p.readDir, strings.TrimPrefix(f, p.dir))
			}
			role := "base"
			if i > 0 || strings.Contains(path.Base(f), "override") {
				role = "override"
			}
			srcs = append(srcs, src{f, role, true})
		}
		for f := range p.diskFiles {
			known := false
			for _, s := range srcs {
				known = known || s.path == f
			}
			if !known {
				srcs = append(srcs, src{f, "variant", false})
			}
		}
	} else {
		base, over := "", ""
		for _, n := range basePrecedence {
			if p.diskFiles[path.Join(dir, n)] && base == "" {
				base = path.Join(dir, n)
			}
		}
		for _, n := range overridePrecedence {
			if p.diskFiles[path.Join(dir, n)] && over == "" {
				over = path.Join(dir, n)
			}
		}
		for f := range p.diskFiles {
			switch f {
			case base:
				srcs = append(srcs, src{f, "base", true})
			case over:
				srcs = append(srcs, src{f, "override", true})
			default:
				srcs = append(srcs, src{f, "variant", false})
			}
		}
	}
	sort.Slice(srcs, func(i, j int) bool {
		ri, rj := roleRank(srcs[i].role), roleRank(srcs[j].role)
		if ri != rj {
			return ri < rj
		}
		return srcs[i].path < srcs[j].path
	})

	// .env first: its variables resolve ${VAR} in the compose files.
	vars := map[string]string{}
	envPath := path.Join(dir, ".env")
	var envFiles []report.EnvFile
	if ef, ok := readEnvFile(env, envPath); ok {
		keys, v := ParseEnv(ef.raw)
		vars = v
		envFiles = append(envFiles, mkEnvFile(env, envPath, keys, nil))
		for _, k := range keys {
			if k == "COMPOSE_FILE" {
				cp.Notes = append(cp.Notes, ".env sets COMPOSE_FILE: the set of active compose files may differ from what Hopover assumed.")
			}
		}
	}

	var merged *File
	for _, s := range srcs {
		cf := report.ComposeFile{Path: s.path, Role: s.role, Active: s.active}
		if s.active {
			b, err := env.FS.ReadFile(s.path, maxComposeBytes)
			if err != nil {
				cf.Error = fileErrText(err)
				env.FileErr("compose", s.path, err)
			} else if f, err := Parse(b); err != nil {
				cf.Error = "YAML parse error"
			} else if merged == nil {
				merged = f
			} else {
				Merge(merged, f)
			}
		}
		cp.Files = append(cp.Files, cf)
	}
	for _, s := range srcs {
		if s.role == "variant" {
			cp.Notes = append(cp.Notes, "Variant compose file present but not part of the active set: "+s.path+". When the project is stopped, Hopover cannot tell which variant you use.")
			break
		}
	}
	if merged == nil {
		merged = &File{Services: map[string]*Svc{}, Volumes: map[string]TopVol{}, Networks: map[string]TopNet{}}
		if len(srcs) > 0 || p.byLabel {
			cp.Notes = append(cp.Notes, "Compose files could not be read; service details come from running containers only.")
		}
	}
	if merged.HasInclude {
		cp.Notes = append(cp.Notes, "Uses the compose 'include' feature: included files are not followed in this version.")
	}
	if merged.HasExtends {
		cp.Notes = append(cp.Notes, "Uses 'extends': extended services are not resolved in this version.")
	}

	// ---- name & id ---------------------------------------------------------
	cp.Name = p.name
	if cp.Name == "" {
		if n, _ := Expand(merged.Name, vars); n != "" {
			cp.Name = n
		} else if n := vars["COMPOSE_PROJECT_NAME"]; n != "" {
			cp.Name = n
		} else {
			cp.Name = ProjectName(p.dir)
		}
	}
	cp.ID = "project:" + cp.Name

	// ---- services ----------------------------------------------------------
	names := map[string]bool{}
	for n := range merged.Services {
		names[n] = true
	}
	byService := map[string][]*docker.Container{}
	for _, c := range p.containers {
		sn := c.Labels["com.docker.compose.service"]
		if sn == "" {
			continue
		}
		names[sn] = true
		byService[sn] = append(byService[sn], c)
	}
	var svcNames []string
	for n := range names {
		svcNames = append(svcNames, n)
	}
	sort.Strings(svcNames)

	envUsed := map[string][]string{}
	netSeen := map[string]report.ProjectNet{}
	volSeen := map[string]bool{}
	deps := map[string][]string{}

	for _, sn := range svcNames {
		def := merged.Services[sn]
		cs := byService[sn]
		sort.Slice(cs, func(i, j int) bool { return cs[i].Name < cs[j].Name })
		svc := report.Service{Name: sn}
		if def != nil {
			svc.Profiles = def.Profiles
			svc.Ports = def.Ports
			svc.Privileged = def.Privileged
			svc.NetworkMode = def.NetworkMode
		}
		// depends_on
		if def != nil {
			svc.DependsOn = def.DependsOn
		} else if len(cs) > 0 {
			for _, d := range strings.Split(cs[0].Labels["com.docker.compose.depends_on"], ",") {
				if n, _, _ := strings.Cut(d, ":"); n != "" {
					svc.DependsOn = append(svc.DependsOn, n)
				}
			}
			sort.Strings(svc.DependsOn)
		}
		deps[sn] = svc.DependsOn

		// env names
		keys := map[string]bool{}
		if def != nil {
			for _, k := range def.EnvKeys {
				keys[k] = true
			}
			for _, ef := range def.EnvFiles {
				ep, _ := Expand(ef.Path, vars)
				if !path.IsAbs(ep) {
					ep = path.Join(dir, ep)
				}
				b, ok := readEnvFile(env, ep)
				if !ok {
					if ef.Required {
						cp.Notes = append(cp.Notes, "env_file referenced by service "+sn+" was not found or not readable: "+ep)
					}
					envFiles = append(envFiles, mkEnvFile(env, ep, nil, nil))
				} else {
					ks, _ := ParseEnv(b.raw)
					envFiles = append(envFiles, mkEnvFile(env, ep, ks, nil))
					for _, k := range ks {
						keys[k] = true
					}
				}
				envUsed[ep] = append(envUsed[ep], sn)
			}
		}
		if len(cs) > 0 {
			for _, k := range cs[0].EnvKeys {
				if !noiseEnv[k] {
					keys[k] = true
				}
			}
		}
		for k := range keys {
			svc.EnvKeys = append(svc.EnvKeys, k)
		}
		sort.Strings(svc.EnvKeys)
		svc.SecretKeys = docker.SecretKeys(svc.EnvKeys)

		// containers
		for _, c := range cs {
			svc.Containers = append(svc.Containers, containerRef(c))
		}
		if len(cs) > 0 {
			svc.Labels = cs[0].SafeLabels()
			svc.Healthcheck = cs[0].HealthcheckText()
			svc.Command = cs[0].Command()
			svc.VersionEnv = nonEmpty(cs[0].SafeEnv)
			svc.Privileged = svc.Privileged || cs[0].Privileged
			if svc.NetworkMode == "" && cs[0].NetworkMode != "default" && !strings.HasSuffix(cs[0].NetworkMode, "_default") {
				svc.NetworkMode = cs[0].NetworkMode
			}
			if len(svc.Ports) == 0 {
				svc.Ports = cs[0].Ports
			}
		}

		// image
		svc.Image = serviceImage(ctx, env, snap, def, cs, dir, vars, cp)

		// mounts
		if len(cs) > 0 {
			for _, m := range cs[0].Mounts {
				svc.Mounts = append(svc.Mounts, actualMount(ctx, env, m))
				if m.Type == "volume" {
					volSeen[m.Name] = true
					res.VolumeUse[m.Name] = append(res.VolumeUse[m.Name], cp.Name+"/"+sn)
				}
			}
		} else if def != nil {
			for _, v := range def.Volumes {
				m, vol := declaredMount(ctx, env, snap, v, cp.Name, dir, vars, merged)
				svc.Mounts = append(svc.Mounts, m)
				if vol != "" {
					volSeen[vol] = true
					res.VolumeUse[vol] = append(res.VolumeUse[vol], cp.Name+"/"+sn)
				}
			}
		}
		if def != nil { // compose-declared named volumes count as declared even when running
			for _, v := range def.Volumes {
				if v.Type == "volume" && v.Source != "" {
					res.Declared[volumeFullName(v.Source, cp.Name, merged)] = cp.ID
				}
			}
		}
		sort.Slice(svc.Mounts, func(i, j int) bool { return svc.Mounts[i].Target < svc.Mounts[j].Target })

		// networks
		var nets []string
		switch {
		case len(cs) > 0:
			nets = cs[0].Networks
		case def != nil && def.NetworkMode == "":
			list := def.Networks
			if len(list) == 0 {
				list = []string{"default"}
			}
			for _, n := range list {
				nets = append(nets, networkFullName(n, cp.Name, merged))
			}
		}
		svc.Networks = nets
		for _, n := range nets {
			if _, ok := netSeen[n]; !ok {
				netSeen[n] = projectNet(n, cp.Name, merged, snap)
			}
		}
		cp.Services = append(cp.Services, svc)
	}
	for key := range merged.Networks {
		full := networkFullName(key, cp.Name, merged)
		if _, ok := netSeen[full]; !ok {
			pn := projectNet(full, cp.Name, merged, snap)
			pn.Declared = key
			netSeen[full] = pn
		}
	}
	for _, n := range sortedKeys(netSeen) {
		cp.Networks = append(cp.Networks, netSeen[n])
	}
	for v := range volSeen {
		cp.Volumes = append(cp.Volumes, "volume:"+v)
	}
	sort.Strings(cp.Volumes)

	// env file report
	merge := map[string]*report.EnvFile{}
	var efOrder []string
	for _, ef := range envFiles {
		ef := ef
		if ex, ok := merge[ef.Path]; ok {
			ex.UsedBy = union(ex.UsedBy, envUsed[ef.Path])
			continue
		}
		ef.UsedBy = union(nil, envUsed[ef.Path])
		merge[ef.Path] = &ef
		efOrder = append(efOrder, ef.Path)
	}
	for _, pth := range efOrder {
		cp.EnvFiles = append(cp.EnvFiles, *merge[pth])
	}

	// state
	running, expected := 0, 0
	for _, s := range cp.Services {
		if len(s.Profiles) == 0 || len(s.Containers) > 0 {
			expected++
		}
		for _, c := range s.Containers {
			if c.State == "running" {
				running++
				break
			}
		}
	}
	switch {
	case running == 0:
		cp.State = "stopped"
	case running < expected:
		cp.State = "partial"
	default:
		cp.State = "running"
	}
	cp.StartOrder = startOrder(deps, env, cp.Name)
	if cp.Services == nil {
		cp.Services = []report.Service{}
	}
	return cp
}

func roleRank(r string) int {
	switch r {
	case "base":
		return 0
	case "override":
		return 1
	}
	return 2
}

func fileErrText(err error) string {
	return redact.Text(err.Error())
}

type envRaw struct{ raw []byte }

func readEnvFile(env *collect.Env, p string) (envRaw, bool) {
	b, err := env.FS.ReadFile(p, maxComposeBytes)
	if err != nil {
		env.FileErr("compose", p, err)
		return envRaw{}, false
	}
	return envRaw{b}, true
}

func mkEnvFile(env *collect.Env, p string, keys, _ []string) report.EnvFile {
	ef := report.EnvFile{Path: p, Keys: keys, SecretKeys: docker.SecretKeys(keys)}
	if ef.Keys == nil {
		ef.Keys = []string{}
	}
	if ef.SecretKeys == nil {
		ef.SecretKeys = []string{}
	}
	if fi, err := env.FS.Lstat(p); err == nil {
		ef.Exists = true
		ef.Mode = fmt.Sprintf("%04o", fi.Mode.Perm())
		if fi.Mode.Perm()&0o004 != 0 && len(ef.SecretKeys) > 0 {
			env.Warn("secrets", p, "env file holds secret-looking variables and is world-readable")
		}
	}
	return ef
}

func containerRef(c *docker.Container) report.ContainerRef {
	return report.ContainerRef{Name: c.Name, ID: c.ID, State: c.Status, Health: c.Health, StartedAt: c.StartedAt, RestartPolicy: c.RestartPolicy}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func networkFullName(key, project string, f *File) string {
	if tn, ok := f.Networks[key]; ok {
		if tn.Name != "" {
			return tn.Name
		}
		if tn.External {
			return key
		}
	}
	return project + "_" + key
}

func projectNet(full, project string, f *File, snap *docker.Snapshot) report.ProjectNet {
	pn := report.ProjectNet{Name: full}
	for key, tn := range f.Networks {
		if networkFullName(key, project, f) == full {
			pn.Declared, pn.External = key, tn.External
		}
	}
	if n := snap.Network(full); n != nil {
		pn.Exists = true
		if n.Labels["com.docker.compose.project"] == "" && full != "bridge" && full != "host" && full != "none" {
			pn.External = true
		}
	}
	return pn
}

func volumeFullName(key, project string, f *File) string {
	if tv, ok := f.Volumes[key]; ok {
		if tv.Name != "" {
			return tv.Name
		}
		if tv.External {
			return key
		}
	}
	return project + "_" + key
}

// startOrder sorts services so dependencies come first. Cycles are noted
// and the remaining services are appended alphabetically.
func startOrder(deps map[string][]string, env *collect.Env, project string) []string {
	remaining := map[string]bool{}
	for s := range deps {
		remaining[s] = true
	}
	var order []string
	for len(remaining) > 0 {
		var ready []string
		for s := range remaining {
			ok := true
			for _, d := range deps[s] {
				if remaining[d] && d != s {
					ok = false
				}
			}
			if ok {
				ready = append(ready, s)
			}
		}
		if len(ready) == 0 {
			env.Warn("compose", project, "circular depends_on between services; start order is partial")
			for s := range remaining {
				ready = append(ready, s)
			}
		}
		sort.Strings(ready)
		for _, s := range ready {
			order = append(order, s)
			delete(remaining, s)
		}
	}
	return order
}

func nonEmpty(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return m
}
