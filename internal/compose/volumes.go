package compose

import (
	"context"
	"regexp"
	"sort"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/docker"
	"github.com/aljaz-h/hopover/internal/report"
)

var reAnon = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Volumes lists every Docker volume with its status, flagging orphans.
func Volumes(ctx context.Context, env *collect.Env, snap *docker.Snapshot, res *Result) []report.Volume {
	running := map[string]bool{}
	attached := map[string]bool{}
	for _, c := range snap.Containers {
		for _, m := range c.Mounts {
			if m.Type == "volume" {
				attached[m.Name] = true
				running[m.Name] = running[m.Name] || c.Running
			}
		}
	}
	out := []report.Volume{}
	for _, v := range snap.Volumes {
		rv := report.Volume{ID: "volume:" + v.Name, Name: v.Name, Driver: v.Driver, Mountpoint: v.Mountpoint,
			Project: v.Labels["com.docker.compose.project"], Anonymous: reAnon.MatchString(v.Name),
			UsedBy: res.VolumeUse[v.Name]}
		if rv.UsedBy == nil {
			rv.UsedBy = []string{}
		}
		switch {
		case running[v.Name]:
			rv.Status, rv.Reason = "in-use", "mounted by a running container"
		case attached[v.Name]:
			rv.Status, rv.Reason = "stopped-container", "mounted only by stopped containers"
		case res.Declared[v.Name] != "":
			rv.Status, rv.Reason = "declared-stopped-project", "declared by "+res.Declared[v.Name]+", which has no containers"
		default:
			rv.Status = "orphaned"
			switch {
			case rv.Anonymous:
				rv.Reason = "anonymous volume not used by any container (leftover of a removed container)"
			case rv.Project != "":
				rv.Reason = "created by compose project '" + rv.Project + "', which has no containers and no compose file was found for it"
			default:
				rv.Reason = "not used by any container and not declared in any compose file found"
			}
			env.Info("volumes", shortName(v.Name), "orphaned volume: "+rv.Reason+"; decide whether to migrate or drop it")
		}
		if v.Mountpoint != "" && v.Driver == "local" {
			rv.SizeBytes, rv.SizeKnown = env.Size(ctx, v.Mountpoint)
			rv.Owners, _ = env.Owners(v.Mountpoint)
		}
		out = append(out, rv)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Networks lists user-defined Docker networks.
func Networks(snap *docker.Snapshot) []report.Network {
	out := []report.Network{}
	for _, n := range snap.Networks {
		if n.Name == "bridge" || n.Name == "host" || n.Name == "none" {
			continue
		}
		subnets := n.Subnets
		if subnets == nil {
			subnets = []string{}
		}
		p := n.Labels["com.docker.compose.project"]
		out = append(out, report.Network{ID: "network:" + n.Name, Name: n.Name, Driver: n.Driver, Project: p,
			External: p == "", IPv6: n.IPv6, Subnets: subnets, Internal: n.Internal})
	}
	return out
}

// shortName abbreviates the 64-digit names of anonymous volumes.
func shortName(n string) string {
	if reAnon.MatchString(n) {
		return "anonymous:" + n[:12]
	}
	return n
}
