package pair

import (
	"context"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/aljaz-h/hopover/internal/docker"
	"github.com/aljaz-h/hopover/internal/host"
	"github.com/aljaz-h/hopover/internal/redact"
)

// DockerStatus reads container names and states with the same read-only, allowlisted commands the
// scan uses (docker ps and docker inspect). Names and states only leave this server.
func DockerStatus(r host.Runner) func(context.Context) Status {
	if r == nil {
		r = host.ExecRunner{Timeout: 20 * time.Second, Scrub: redact.Text}
	}
	return func(ctx context.Context) Status {
		st := Status{Containers: []Container{}}
		ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		out, err := r.Run(ctx, host.Cmd{Name: "docker", Args: []string{"ps", "-a", "--no-trunc", "--format", "{{.ID}}"}})
		if err != nil {
			st.Error = "docker did not answer: " + cleanText(err.Error(), 120)
			return st
		}
		var ids []string
		for _, l := range strings.Split(string(out), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				ids = append(ids, l)
			}
		}
		for len(ids) > 0 {
			n := min(40, len(ids))
			b, err := r.Run(ctx, host.Cmd{Name: "docker", Args: append([]string{"inspect", "--type", "container"}, ids[:n]...)})
			ids = ids[n:]
			if err != nil && len(b) == 0 {
				st.Error = "docker inspect failed"
				continue
			}
			cs, perr := docker.ParseContainers(b)
			if perr != nil {
				st.Error = "could not read docker's answer"
				continue
			}
			for _, c := range cs {
				st.Containers = append(st.Containers, Container{Name: c.Name, State: c.Status})
			}
		}
		sort.Slice(st.Containers, func(i, j int) bool { return st.Containers[i].Name < st.Containers[j].Name })
		return st
	}
}

// Hostname is this server's name for the other side.
func Hostname() string {
	h, _ := os.Hostname()
	if h == "" {
		return "unknown"
	}
	return cleanText(h, 64)
}
