package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

var (
	ErrNotLive      = errors.New("command execution is disabled when --root is not /")
	ErrNotAllowed   = errors.New("command is not on the read-only allowlist")
	ErrNotInstalled = errors.New("no trusted binary found")
)

// Cmd is a logical command: Name is a key of the allowlist (never a path),
// Args are validated against the allowlist's argument patterns.
type Cmd struct {
	Name string
	Args []string
}

func (c Cmd) String() string { return strings.TrimSpace(c.Name + " " + strings.Join(c.Args, " ")) }

// Runner executes allowlisted commands. On a non-zero exit Run returns the
// stdout it got together with the error, because some commands (docker
// inspect with one unknown name) still print useful output.
type Runner interface {
	Run(ctx context.Context, c Cmd) ([]byte, error)
}

// DeniedRunner refuses everything. It is used whenever --root is not "/".
type DeniedRunner struct{}

func (DeniedRunner) Run(context.Context, Cmd) ([]byte, error) { return nil, ErrNotLive }

// CmdError is a failed command. Its message is already scrubbed.
type CmdError struct {
	Name     string
	ExitCode int
	Msg      string
}

func (e *CmdError) Error() string {
	if e.Msg == "" {
		return fmt.Sprintf("%s: exit status %d", e.Name, e.ExitCode)
	}
	return fmt.Sprintf("%s: exit status %d: %s", e.Name, e.ExitCode, e.Msg)
}

// ExecRunner runs allowlisted commands by absolute path with a clean
// environment, no stdin, no shell, a timeout and an output cap.
type ExecRunner struct {
	Timeout   time.Duration       // per command; default 60s
	MaxOutput int                 // bytes; default 64 MiB
	Scrub     func(string) string // applied to stderr before it enters an error
	Logf      func(format string, args ...any)
}

var cleanEnv = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "LANG=C", "HOME=/nonexistent"}

func (r ExecRunner) Run(ctx context.Context, c Cmd) ([]byte, error) {
	if err := Validate(c); err != nil {
		return nil, err
	}
	bin, err := trustedBinary(c.Name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.Name, err)
	}
	argv := append([]string{bin}, c.Args...)
	if c.Name == "du" { // keep the scan from competing with the apps for disk
		if ion, err := trustedBinary("ionice"); err == nil {
			if nice, err := trustedBinary("nice"); err == nil {
				argv = append([]string{ion, "-c3", nice, "-n", "19"}, argv...)
			}
		}
	}
	timeout := r.Timeout
	if timeout == 0 {
		timeout = 60 * time.Second
	}
	maxOut := r.MaxOutput
	if maxOut == 0 {
		maxOut = 64 << 20
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if r.Logf != nil {
		r.Logf("exec: %s", c)
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = cleanEnv
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	var stdout, stderr capBuffer
	stdout.max, stderr.max = maxOut, 16<<10
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	if stdout.over {
		return nil, fmt.Errorf("%s: output exceeded %d bytes", c.Name, maxOut)
	}
	if runErr != nil {
		ce := &CmdError{Name: c.Name, ExitCode: -1}
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			ce.ExitCode = ee.ExitCode()
		}
		msg := strings.TrimSpace(stderr.String())
		if i := strings.IndexByte(msg, '\n'); i >= 0 {
			msg = msg[:i]
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
		if ctx.Err() != nil {
			msg = "timed out or cancelled"
		}
		if r.Scrub != nil {
			msg = r.Scrub(msg)
		}
		ce.Msg = msg
		return stdout.Bytes(), ce
	}
	return stdout.Bytes(), nil
}

// capBuffer keeps at most max bytes. The buffer is a named field, not embedded: an embedded
// bytes.Buffer would expose ReadFrom, which os/exec's io.Copy uses instead of Write, and the cap
// would never apply.
type capBuffer struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (b *capBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.buf.Len()+len(p) > b.max {
		b.over = true
		p = p[:max(0, b.max-b.buf.Len())]
	}
	b.buf.Write(p)
	return n, nil // never fail the child
}

func (b *capBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *capBuffer) String() string { return b.buf.String() }
func (b *capBuffer) Len() int       { return b.buf.Len() }

var binaries = map[string][]string{
	"docker": {"/usr/bin/docker", "/usr/local/bin/docker", "/snap/bin/docker"},
	"ss":     {"/usr/bin/ss", "/bin/ss", "/usr/sbin/ss", "/sbin/ss"},
	"ip":     {"/usr/sbin/ip", "/sbin/ip", "/usr/bin/ip", "/bin/ip"},
	"df":     {"/usr/bin/df", "/bin/df"},
	"du":     {"/usr/bin/du", "/bin/du"},
	"ionice": {"/usr/bin/ionice", "/bin/ionice"},
	"nice":   {"/usr/bin/nice", "/bin/nice"},
}

// trustedBinary returns the first candidate that exists, is executable and
// (after resolving symlinks) is a root-owned regular file that nobody else
// can write. We run as root, so we do not run binaries others could replace.
func trustedBinary(name string) (string, error) {
	for _, cand := range binaries[name] {
		real, err := filepath.EvalSymlinks(cand)
		if err != nil {
			continue
		}
		st, err := os.Stat(real)
		if err != nil || !st.Mode().IsRegular() || st.Mode()&0o111 == 0 || st.Mode()&0o022 != 0 {
			continue
		}
		if s, ok := st.Sys().(*syscall.Stat_t); !ok || s.Uid != 0 {
			continue
		}
		return cand, nil
	}
	return "", ErrNotInstalled
}
