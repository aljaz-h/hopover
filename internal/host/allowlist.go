package host

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
)

// The allowlist is the complete list of commands Hopover may run on a live
// server. Every rule fixes the subcommand and flags literally and validates
// each variable argument against a strict pattern, so a rule can never be
// bent into a write operation or an option injection.

type matcher func(string) bool

func lit(s string) matcher { return func(a string) bool { return a == s } }

func rx(expr string) matcher {
	re := regexp.MustCompile(expr)
	return func(a string) bool { return len(a) <= 400 && re.MatchString(a) }
}

func absPath(a string) bool {
	return len(a) > 0 && len(a) <= 4096 && a[0] == '/' && path.Clean(a) == a &&
		!strings.ContainsAny(a, "\x00\n\r")
}

type pattern struct {
	usage            string
	fixed            []matcher
	rest             matcher
	restMin, restMax int
}

func P(args ...string) pattern {
	p := pattern{usage: strings.Join(args, " ")}
	for _, a := range args {
		p.fixed = append(p.fixed, lit(a))
	}
	return p
}

func (p pattern) Rest(label string, m matcher, min, max int) pattern {
	p.rest, p.restMin, p.restMax = m, min, max
	p.usage += " <" + label + ">"
	if max > 1 {
		p.usage += "..."
	}
	return p
}

func (p pattern) match(args []string) bool {
	if len(args) < len(p.fixed) {
		return false
	}
	for i, m := range p.fixed {
		if !m(args[i]) {
			return false
		}
	}
	rest := args[len(p.fixed):]
	if p.rest == nil {
		return len(rest) == 0
	}
	if len(rest) < p.restMin || len(rest) > p.restMax {
		return false
	}
	for _, a := range rest {
		if !p.rest(a) {
			return false
		}
	}
	return true
}

var (
	containerID = rx(`^[0-9a-f]{12,64}$`)
	networkID   = rx(`^[0-9a-f]{12,64}$`)
	volumeName  = rx(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)
	// image ID, short ID or reference; cannot start with '-'.
	imageRef = rx(`^[A-Za-z0-9][A-Za-z0-9._/:@-]{0,299}$`)
)

var rules = map[string][]pattern{
	"docker": {
		P("version", "--format", "{{.Server.Version}}"),
		P("compose", "version", "--short"),
		P("ps", "-a", "--no-trunc", "--format", "{{.ID}}"),
		P("inspect", "--type", "container").Rest("container-id", containerID, 1, 100),
		P("image", "inspect").Rest("image-id-or-ref", imageRef, 1, 50),
		P("volume", "ls", "--format", "{{.Name}}"),
		P("volume", "inspect").Rest("volume-name", volumeName, 1, 100),
		P("network", "ls", "--no-trunc", "--format", "{{.ID}}"),
		P("network", "inspect").Rest("network-id", networkID, 1, 100),
	},
	"ss": {P("-H", "-ltunp")},
	"ip": {P("-j", "addr", "show")},
	"df": {P("-P", "-T", "-B1", "-x", "tmpfs", "-x", "devtmpfs", "-x", "squashfs", "-x", "overlay")},
	"du": {P("-sx", "--block-size=1", "--").Rest("absolute-path", absPath, 1, 1)},
}

// Validate checks c against the allowlist.
func Validate(c Cmd) error {
	for _, p := range rules[c.Name] {
		if p.match(c.Args) {
			return nil
		}
	}
	return fmt.Errorf("%w: %q", ErrNotAllowed, c.Name)
}

// Allowed lists the allowlist in human-readable form (for `hopover allowlist`).
func Allowed() []string {
	var out []string
	for name, ps := range rules {
		for _, p := range ps {
			out = append(out, name+" "+p.usage)
		}
	}
	sort.Strings(out)
	return out
}
