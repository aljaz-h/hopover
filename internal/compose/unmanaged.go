package compose

import (
	"context"
	"strings"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/docker"
	"github.com/aljaz-h/hopover/internal/report"
)

func unmanaged(ctx context.Context, env *collect.Env, snap *docker.Snapshot, c *docker.Container, res *Result) report.UnmanagedContainer {
	u := report.UnmanagedContainer{
		ID: "container:" + c.Name, Name: c.Name, State: c.Status, NeedsAttention: true,
		Container: containerRef(c), Networks: c.Networks, Ports: c.Ports,
		Labels: c.SafeLabels(), Healthcheck: c.HealthcheckText(), Command: c.Command(),
		Privileged: c.Privileged, NetworkMode: c.NetworkMode, VersionEnv: nonEmpty(c.SafeEnv),
	}
	for _, k := range c.EnvKeys {
		if !noiseEnv[k] {
			u.EnvKeys = append(u.EnvKeys, k)
		}
	}
	u.SecretKeys = docker.SecretKeys(u.EnvKeys)
	portainerLabel := false
	for k := range c.Labels {
		if strings.HasPrefix(k, "io.portainer.") {
			portainerLabel = true
		}
	}
	switch {
	case c.Labels["com.docker.swarm.service.name"] != "":
		u.Origin = "swarm"
		u.Reason = "Docker Swarm service task: Swarm is not supported, migrate manually."
	case rePortainerImg.MatchString(c.ImageRef):
		u.Origin = "portainer-server"
		u.Reason = "This is Portainer itself. Its data volume holds stack definitions and settings; migrate it deliberately (same version) or set Portainer up fresh."
	case portainerLabel:
		u.Origin = "portainer"
		u.Reason = "Created through Portainer (no Compose project). Recreate it from its settings on the new server, or move it into a compose file."
	default:
		u.Origin = "docker-run"
		u.Reason = "Started with plain docker run (no Compose project). Hopover cannot recreate it automatically: review mounts, ports, env names and restart policy below and recreate it by hand or write a compose file."
	}
	u.Image = serviceImage(ctx, env, snap, nil, []*docker.Container{c}, "/", nil, &report.ComposeProject{Name: "container"})
	for _, m := range c.Mounts {
		u.Mounts = append(u.Mounts, actualMount(ctx, env, m))
		if m.Type == "volume" {
			res.VolumeUse[m.Name] = append(res.VolumeUse[m.Name], "container/"+c.Name)
		}
	}
	env.Warn("unmanaged", c.Name, u.Origin+": "+u.Reason)
	return u
}
