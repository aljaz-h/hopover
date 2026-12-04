// Package docker reads the state of the local Docker daemon through the
// allowlisted read-only commands (ps, inspect, volume/network/image
// listing). Raw inspect data stays in memory; only whitelisted fields are
// kept, and environment variables are reduced to names.
package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/redact"
)

type Mount struct {
	Type, Name, Source, Destination, Driver string
	RW                                      bool
}

type Container struct {
	ID, Name, ImageRef, ImageID, Created string
	Status, StartedAt, Health            string
	Running                              bool
	RestartPolicy                        string
	Labels                               map[string]string // raw, scrub before reporting
	EnvKeys                              []string
	SafeEnv                              map[string]string // a few non-secret version variables
	Cmd, Entrypoint, Healthcheck         []string          // raw, scrub before reporting
	Mounts                               []Mount
	Networks                             []string
	Ports                                []string
	Privileged                           bool
	NetworkMode                          string
}

type Image struct {
	ID, Created, Version, Arch string
	Tags, Digests              []string
	Size                       int64
}

type Volume struct {
	Name, Driver, Mountpoint string
	Labels                   map[string]string
}

type Network struct {
	ID, Name, Driver string
	IPv6, Internal   bool
	Subnets          []string
	Labels           map[string]string
}

type Snapshot struct {
	Available      bool
	ServerVersion  string
	ComposeVersion string
	Containers     []*Container
	Images         map[string]*Image // by image ID
	ImageByRef     map[string]string // ref -> image ID ("" = not present locally)
	Volumes        []*Volume
	Networks       []*Network
}

func (s *Snapshot) ContainerByID(id string) *Container {
	for _, c := range s.Containers {
		if c.ID == id {
			return c
		}
	}
	return nil
}

func (s *Snapshot) Volume(name string) *Volume {
	for _, v := range s.Volumes {
		if v.Name == name {
			return v
		}
	}
	return nil
}

func (s *Snapshot) Network(name string) *Network {
	for _, n := range s.Networks {
		if n.Name == name {
			return n
		}
	}
	return nil
}

// safeEnvKeys are the only environment variables whose values are read:
// they are image version markers, never secrets.
var safeEnvKeys = map[string]bool{"NPM_BUILD_VERSION": true, "PG_VERSION": true, "PG_MAJOR": true}

// Collect reads the daemon state. It never fails: problems become partial
// sections in the report.
func Collect(ctx context.Context, env *collect.Env) *Snapshot {
	s := &Snapshot{Images: map[string]*Image{}, ImageByRef: map[string]string{}}
	if !env.Live {
		env.AddPartial("docker", "Docker was not queried because --root is not /")
		return s
	}
	out, err := env.Exec(ctx, "docker", "version", "--format", "{{.Server.Version}}")
	if err != nil {
		env.AddPartial("docker", "Docker is not reachable: "+err.Error())
		return s
	}
	s.Available = true
	s.ServerVersion = strings.TrimSpace(string(out))
	if o, err := env.Exec(ctx, "docker", "compose", "version", "--short"); err == nil {
		s.ComposeVersion = strings.TrimSpace(string(o))
	}

	ids := lines(env, ctx, "docker", "ps", "-a", "--no-trunc", "--format", "{{.ID}}")
	for _, chunk := range chunks(ids, 40) {
		args := append([]string{"inspect", "--type", "container"}, chunk...)
		b, err := env.Exec(ctx, "docker", args...)
		if err != nil && len(b) == 0 {
			env.AddPartial("docker", "docker inspect (containers) failed: "+err.Error())
			continue
		}
		cs, perr := ParseContainers(b)
		if perr != nil {
			env.AddPartial("docker", "could not parse docker inspect output: "+perr.Error())
			continue
		}
		s.Containers = append(s.Containers, cs...)
	}
	sort.Slice(s.Containers, func(i, j int) bool { return s.Containers[i].Name < s.Containers[j].Name })

	seen := map[string]bool{}
	var imgIDs []string
	for _, c := range s.Containers {
		if c.ImageID != "" && !seen[c.ImageID] {
			seen[c.ImageID] = true
			imgIDs = append(imgIDs, c.ImageID)
		}
	}
	for _, chunk := range chunks(imgIDs, 40) {
		b, err := env.Exec(ctx, "docker", append([]string{"image", "inspect"}, chunk...)...)
		if err != nil && len(b) == 0 {
			env.AddPartial("docker", "docker image inspect failed: "+err.Error())
			continue
		}
		s.addImages(b)
	}

	for _, chunk := range chunks(lines(env, ctx, "docker", "volume", "ls", "--format", "{{.Name}}"), 50) {
		b, err := env.Exec(ctx, "docker", append([]string{"volume", "inspect"}, chunk...)...)
		if err != nil && len(b) == 0 {
			env.AddPartial("docker", "docker volume inspect failed: "+err.Error())
			continue
		}
		vs, perr := ParseVolumes(b)
		if perr != nil {
			env.AddPartial("docker", "could not parse docker volume inspect output")
			continue
		}
		s.Volumes = append(s.Volumes, vs...)
	}
	sort.Slice(s.Volumes, func(i, j int) bool { return s.Volumes[i].Name < s.Volumes[j].Name })

	for _, chunk := range chunks(lines(env, ctx, "docker", "network", "ls", "--no-trunc", "--format", "{{.ID}}"), 50) {
		b, err := env.Exec(ctx, "docker", append([]string{"network", "inspect"}, chunk...)...)
		if err != nil && len(b) == 0 {
			env.AddPartial("docker", "docker network inspect failed: "+err.Error())
			continue
		}
		ns, perr := ParseNetworks(b)
		if perr != nil {
			env.AddPartial("docker", "could not parse docker network inspect output")
			continue
		}
		s.Networks = append(s.Networks, ns...)
	}
	sort.Slice(s.Networks, func(i, j int) bool { return s.Networks[i].Name < s.Networks[j].Name })
	return s
}

func lines(env *collect.Env, ctx context.Context, name string, args ...string) []string {
	b, err := env.Exec(ctx, name, args...)
	if err != nil {
		env.AddPartial("docker", fmt.Sprintf("%s %s failed: %v", name, args[0], err))
		return nil
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func chunks(in []string, n int) [][]string {
	var out [][]string
	for len(in) > 0 {
		k := min(n, len(in))
		out = append(out, in[:k])
		in = in[k:]
	}
	return out
}

func (s *Snapshot) addImages(b []byte) {
	imgs, err := ParseImages(b)
	if err != nil {
		return
	}
	for _, im := range imgs {
		s.Images[im.ID] = im
		for _, t := range im.Tags {
			s.ImageByRef[t] = im.ID
		}
	}
}

// EnsureImage looks an image up by reference (used for stopped projects that
// have no container). It returns nil when the image is not present locally.
func (s *Snapshot) EnsureImage(ctx context.Context, env *collect.Env, ref string) *Image {
	if !s.Available {
		return nil
	}
	if id, ok := s.ImageByRef[ref]; ok {
		return s.Images[id]
	}
	b, _ := env.Exec(ctx, "docker", "image", "inspect", ref)
	s.addImages(b)
	var im *Image
	if imgs, err := ParseImages(b); err == nil && len(imgs) > 0 {
		im = s.Images[imgs[0].ID]
		s.ImageByRef[ref] = imgs[0].ID
	} else {
		s.ImageByRef[ref] = ""
	}
	return im
}

// ---- parsing ---------------------------------------------------------------

type inspectContainer struct {
	ID      string `json:"Id"`
	Name    string
	Created string
	Image   string
	State   struct {
		Status    string
		Running   bool
		StartedAt string
		Health    *struct{ Status string }
	}
	HostConfig struct {
		RestartPolicy struct {
			Name string
		}
		NetworkMode  string
		Privileged   bool
		PortBindings map[string][]struct{ HostIp, HostPort string }
	}
	Mounts []struct {
		Type, Name, Source, Destination, Driver string
		RW                                      bool
	}
	Config struct {
		Image       string
		Env         []string
		Cmd         []string
		Entrypoint  []string
		Labels      map[string]string
		Healthcheck *struct{ Test []string }
	}
	NetworkSettings struct {
		Networks map[string]json.RawMessage
	}
}

// ParseContainers parses `docker inspect --type container` output.
func ParseContainers(b []byte) ([]*Container, error) {
	var raw []inspectContainer
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	var out []*Container
	for _, r := range raw {
		c := &Container{
			ID: r.ID, Name: strings.TrimPrefix(r.Name, "/"), ImageRef: r.Config.Image, ImageID: r.Image,
			Created: r.Created, Status: r.State.Status, Running: r.State.Running, StartedAt: r.State.StartedAt,
			RestartPolicy: r.HostConfig.RestartPolicy.Name, Labels: r.Config.Labels,
			Cmd: r.Config.Cmd, Entrypoint: r.Config.Entrypoint,
			Privileged: r.HostConfig.Privileged, NetworkMode: r.HostConfig.NetworkMode,
			SafeEnv: map[string]string{},
		}
		if r.State.Health != nil {
			c.Health = r.State.Health.Status
		}
		if r.Config.Healthcheck != nil {
			c.Healthcheck = r.Config.Healthcheck.Test
		}
		for _, kv := range r.Config.Env {
			k, v, _ := strings.Cut(kv, "=")
			c.EnvKeys = append(c.EnvKeys, k)
			if safeEnvKeys[k] {
				c.SafeEnv[k] = v
			}
		}
		sort.Strings(c.EnvKeys)
		for _, m := range r.Mounts {
			c.Mounts = append(c.Mounts, Mount{Type: m.Type, Name: m.Name, Source: m.Source, Destination: m.Destination, Driver: m.Driver, RW: m.RW})
		}
		sort.Slice(c.Mounts, func(i, j int) bool { return c.Mounts[i].Destination < c.Mounts[j].Destination })
		for n := range r.NetworkSettings.Networks {
			c.Networks = append(c.Networks, n)
		}
		sort.Strings(c.Networks)
		for port, bs := range r.HostConfig.PortBindings {
			for _, b := range bs {
				s := b.HostPort + ":" + port
				if b.HostIp != "" && b.HostIp != "0.0.0.0" && b.HostIp != "::" {
					s = b.HostIp + ":" + s
				}
				c.Ports = append(c.Ports, s)
			}
		}
		sort.Strings(c.Ports)
		out = append(out, c)
	}
	return out, nil
}

// ParseImages parses `docker image inspect` output.
func ParseImages(b []byte) ([]*Image, error) {
	var raw []struct {
		ID           string `json:"Id"`
		RepoTags     []string
		RepoDigests  []string
		Created      string
		Size         int64
		Architecture string
		Config       struct{ Labels map[string]string }
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	var out []*Image
	for _, r := range raw {
		out = append(out, &Image{ID: r.ID, Tags: r.RepoTags, Digests: r.RepoDigests, Created: r.Created, Size: r.Size,
			Arch: r.Architecture, Version: redact.Text(r.Config.Labels["org.opencontainers.image.version"])})
	}
	return out, nil
}

func ParseVolumes(b []byte) ([]*Volume, error) {
	var raw []struct {
		Name, Driver, Mountpoint string
		Labels                   map[string]string
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	var out []*Volume
	for _, r := range raw {
		out = append(out, &Volume{Name: r.Name, Driver: r.Driver, Mountpoint: r.Mountpoint, Labels: r.Labels})
	}
	return out, nil
}

func ParseNetworks(b []byte) ([]*Network, error) {
	var raw []struct {
		ID, Name, Driver string
		EnableIPv6       bool
		Internal         bool
		Labels           map[string]string
		IPAM             struct{ Config []struct{ Subnet string } }
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	var out []*Network
	for _, r := range raw {
		n := &Network{ID: r.ID, Name: r.Name, Driver: r.Driver, IPv6: r.EnableIPv6, Internal: r.Internal, Labels: r.Labels}
		for _, c := range r.IPAM.Config {
			if c.Subnet != "" {
				n.Subnets = append(n.Subnets, c.Subnet)
			}
		}
		out = append(out, n)
	}
	return out, nil
}

// ---- scrubbed views for the report -------------------------------------------

// Command returns the scrubbed entrypoint+cmd line.
func (c *Container) Command() string {
	return redact.Text(strings.TrimSpace(strings.Join(append(append([]string{}, c.Entrypoint...), c.Cmd...), " ")))
}

// HealthcheckText returns the scrubbed healthcheck command.
func (c *Container) HealthcheckText() string {
	if len(c.Healthcheck) == 0 || c.Healthcheck[0] == "NONE" {
		return ""
	}
	return redact.Text(strings.TrimSpace(strings.Join(c.Healthcheck, " ")))
}

// SafeLabels returns the container's labels with secrets scrubbed, minus the
// compose bookkeeping labels that the project model already carries.
func (c *Container) SafeLabels() map[string]string {
	out := map[string]string{}
	keys := make([]string, 0, len(c.Labels))
	for k := range c.Labels {
		if strings.HasPrefix(k, "com.docker.compose.") || strings.HasPrefix(k, "org.opencontainers.") {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i, k := range keys {
		if i >= 50 {
			break
		}
		v := c.Labels[k]
		if len(v) > 512 {
			v = v[:512] + "…"
		}
		out[k] = redact.KV(k, v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// SecretKeys returns the subset of env names that look secret.
func SecretKeys(keys []string) []string {
	var out []string
	for _, k := range keys {
		if redact.SensitiveKey(k) {
			out = append(out, k)
		}
	}
	return out
}
