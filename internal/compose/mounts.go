package compose

import (
	"context"
	"io/fs"
	"path"
	"strings"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/docker"
	"github.com/aljaz-h/hopover/internal/report"
)

// FillMount adds existence, size and numeric ownership to a mount.
func FillMount(ctx context.Context, env *collect.Env, m *report.Mount) {
	if m.Type == "tmpfs" || m.Source == "" {
		return
	}
	fi, err := env.FS.Lstat(m.Source)
	if err != nil {
		env.FileErr("mounts", m.Source, err)
		if m.Note == "" {
			m.Note = "source does not exist (or is unreadable) on this host"
		}
		return
	}
	m.Exists = true
	if fi.Mode&fs.ModeSocket != 0 || fi.Mode&fs.ModeDevice != 0 {
		m.Note = "socket/device, host specific and not copied"
		if strings.HasSuffix(m.Source, "docker.sock") {
			m.Note = "Docker socket: this container can control Docker on this host"
			env.Warn("mounts", m.Source, "a container mounts the Docker socket; check it still makes sense on the new server")
		}
		return
	}
	if collect.IsVirtualPath(m.Source) {
		m.Note = "system path, not copied"
		return
	}
	m.SizeBytes, m.SizeKnown = env.Size(ctx, m.Source)
	m.Owners, m.Sampled = env.Owners(m.Source)
}

func actualMount(ctx context.Context, env *collect.Env, m docker.Mount) report.Mount {
	rm := report.Mount{Type: m.Type, Source: m.Source, Target: m.Destination, Volume: m.Name, ReadOnly: !m.RW}
	FillMount(ctx, env, &rm)
	return rm
}

// declaredMount turns a compose volume entry into a mount for a project that
// has no containers. It returns the full docker volume name for named ones.
func declaredMount(ctx context.Context, env *collect.Env, snap *docker.Snapshot, v VolSpec, project, dir string, vars map[string]string, f *File) (report.Mount, string) {
	m := report.Mount{Type: v.Type, Target: v.Target, ReadOnly: v.ReadOnly}
	switch v.Type {
	case "bind":
		src, unres := Expand(v.Source, vars)
		switch {
		case unres:
			m.Source, m.Note = src, "contains a variable that Hopover could not resolve (set in the shell or a secret .env value)"
			return m, ""
		case strings.HasPrefix(src, "~"):
			m.Source, m.Note = src, "~ path not resolved"
			return m, ""
		case !path.IsAbs(src):
			src = path.Join(dir, src)
		}
		m.Source = path.Clean(src)
		FillMount(ctx, env, &m)
		return m, ""
	case "volume":
		if v.Source == "" {
			m.Note = "anonymous volume"
			return m, ""
		}
		key, _ := Expand(v.Source, vars)
		full := volumeFullName(key, project, f)
		m.Volume = full
		if vol := snap.Volume(full); vol != nil {
			m.Source = vol.Mountpoint
			FillMount(ctx, env, &m)
		} else {
			m.Note = "volume does not exist on this host yet"
		}
		return m, full
	}
	return m, ""
}
