package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"

	"github.com/aljaz-h/hopover/internal/migrate"
	"github.com/aljaz-h/hopover/internal/selection"
)

// generateCmd writes the migration script. It reads two local files and
// writes one; it contacts no server.
func generateCmd(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("generate", flag.ContinueOnError)
	fl.SetOutput(stderr)
	rep := fl.String("report", "hopover-report.json", "report written by `hopover scan`")
	selp := fl.String("selection", "hopover-selection.json", "selection written by `hopover select`")
	out := fl.String("out", "migrate.sh", "script to write (mode 0700)")
	host := fl.String("old-host", "", "address of the OLD server, as reachable from the new one (required)")
	user := fl.String("old-user", "root", "SSH user on the old server")
	port := fl.Int("old-port", 22, "SSH port on the old server")
	key := fl.String("ssh-key", "", "private key ON THE NEW SERVER for the temporary access (default: ssh's own)")
	fp := fl.String("old-host-fingerprint", "", "SHA256:... fingerprint of the old server's SSH host key (required; get it on the old server with: ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub)")
	sudo := fl.Bool("old-sudo", false, "use passwordless `sudo -n` on the old server (when --old-user is not root)")
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	if *host == "" || *fp == "" {
		fmt.Fprintln(stderr, "hopover: --old-host and --old-host-fingerprint are required")
		return 1
	}
	r, err := selection.LoadReport(*rep)
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	sf, err := selection.LoadSelection(*selp)
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	if sf.ReportTime != r.GeneratedAt {
		fmt.Fprintln(stderr, "hopover: the selection was made from a different scan; run `hopover select` again")
		return 1
	}
	res, err := migrate.Generate(migrate.Options{Report: r, Selected: sf.Selected, OldHost: *host, OldUser: *user, OldPort: *port,
		KeyPath: *key, Fingerprint: *fp, OldSudo: *sudo, Version: version})
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	if fi, err := os.Lstat(*out); err == nil && !fi.Mode().IsRegular() {
		fmt.Fprintf(stderr, "hopover: %s exists and is not a regular file\n", *out)
		return 1
	}
	f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, fs.FileMode(0o700))
	if err == nil {
		err = f.Chmod(0o700)
		if err == nil {
			_, err = f.Write(res.Script)
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	fmt.Fprintf(stdout, "Wrote %s (%d bytes). It has not been run, and nothing was contacted.\n\n", *out, len(res.Script))
	for _, m := range res.Warnings {
		fmt.Fprintf(stdout, "WARNING: %s\n\n", m)
	}
	for _, n := range res.Notes {
		fmt.Fprintln(stdout, "note:  ", n)
	}
	for _, m := range res.Manual {
		fmt.Fprintln(stdout, "MANUAL:", m)
	}
	fmt.Fprintf(stdout, `
How to use it:
  1. On the NEW server, create a temporary SSH key:  ssh-keygen -t ed25519 -f /root/hopover_key -N ''
     (generate this script with --ssh-key /root/hopover_key so it uses that key)
  2. Add /root/hopover_key.pub to ~/.ssh/authorized_keys of %s@%s (temporary; remove it at the end).
  3. Copy %s to the new server and run, as root:
       ./%s prepare       # checks, Docker, images   (old server untouched)
       ./%s copy          # first copy, apps keep running
       ./%s cutover       # stops old apps, dumps DBs, final copy, starts here, verifies
  4. Test, switch DNS, then ./%s enable-jobs. Re-run any command to resume after a failure.
`, *user, *host, *out, *out, *out, *out, *out)
	return 0
}
