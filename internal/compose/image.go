package compose

import (
	"context"
	"path"
	"strings"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/docker"
	"github.com/aljaz-h/hopover/internal/report"
)

const buildNote = "Built locally. Uncommitted changes cannot be ruled out, so the git commit alone does not reproduce this image; keep the exact image (ID) or copy the build context as it is on disk."

func serviceImage(ctx context.Context, env *collect.Env, snap *docker.Snapshot, def *Svc, cs []*docker.Container, dir string, vars map[string]string, cp *report.ComposeProject) report.Image {
	img := report.Image{Source: "unknown"}
	var di *docker.Image
	svc := "?"
	switch {
	case len(cs) > 0:
		c := cs[0]
		svc = c.Labels["com.docker.compose.service"]
		if svc == "" {
			svc = c.Name
		}
		img.Ref, img.ID = c.ImageRef, c.ImageID
		di = snap.Images[c.ImageID]
	case def != nil && def.Image != "":
		ref, unres := Expand(def.Image, vars)
		img.Ref = ref
		if unres {
			env.Info("images", cp.Name, "image reference contains an unresolved variable: "+ref)
		} else {
			di = snap.EnsureImage(ctx, env, ref)
		}
	case def != nil && def.Build != nil:
		img.Ref = "(built from compose build:)"
	}
	if di != nil {
		img.ID, img.Digests, img.Tags, img.Created = di.ID, di.Digests, di.Tags, di.Created
		img.Version, img.SizeBytes, img.Pinned = di.Version, di.Size, true
	}
	hasBuild := def != nil && def.Build != nil
	switch {
	case hasBuild:
		img.Source = "local-build"
	case di != nil && len(di.Digests) > 0:
		img.Source = "registry"
	case di != nil:
		img.Source = "local-build"
	case img.Ref != "" && !strings.HasPrefix(img.Ref, "("):
		img.Source = "registry"
	}
	if img.Source == "local-build" {
		b := &report.Build{Note: buildNote}
		if hasBuild {
			ctxDir, _ := Expand(def.Build.Context, vars)
			if !path.IsAbs(ctxDir) {
				ctxDir = path.Join(dir, ctxDir)
			}
			b.Context = path.Clean(ctxDir)
			b.Dockerfile = def.Build.Dockerfile
			if br, commit, ok := GitHead(env, b.Context); ok {
				b.GitBranch, b.GitCommit = br, commit
			} else {
				b.Note += " The build context is not a git repository (or its .git is unreadable)."
			}
		} else {
			b.Note = "Image has no registry digest: it was built or loaded locally and the build context is unknown. " + buildNote
		}
		img.Build = b
		env.Warn("images", cp.Name+"/"+svc, "locally built image: uncommitted changes cannot be ruled out; copy the exact image or the build context as it is")
	}
	if !img.Pinned && img.Source == "registry" && img.Ref != "" && !strings.Contains(img.Ref, "@sha256:") {
		if t := tagOf(img.Ref); t == "" || t == "latest" {
			env.Warn("images", cp.Name+"/"+svc, "image "+img.Ref+" has no fixed tag and is not present locally: the exact version to migrate is unknown")
		}
	}
	return img
}

func tagOf(ref string) string {
	last := ref[strings.LastIndex(ref, "/")+1:]
	if i := strings.LastIndex(last, ":"); i >= 0 {
		return last[i+1:]
	}
	return ""
}
