package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/host"
	"github.com/aljaz-h/hopover/internal/redact"
	"github.com/aljaz-h/hopover/internal/report"
	"github.com/aljaz-h/hopover/internal/scan"
	"github.com/aljaz-h/hopover/internal/selection"
	"github.com/aljaz-h/hopover/internal/ui"
	"github.com/aljaz-h/hopover/internal/web"
)

// selectCmd serves the selection page. It reads the report and writes only
// the selection file (and, when you click "Scan again", a fresh report from
// the same fixed read-only scan as `hopover scan`).
func selectCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("select", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rep := fs.String("report", "hopover-report.json", "report written by `hopover scan`")
	out := fs.String("out", "hopover-selection.json", "where the selection is saved (mode 0600)")
	addr := fs.String("addr", "127.0.0.1:8484", "listen address; must be a loopback address (use an SSH tunnel from your computer)")
	noScan := fs.Bool("no-scan", false, "turn off the \"Scan again\" button")
	var dirs multi
	fs.Var(&dirs, "compose-dir", "extra directory \"Scan again\" searches for Compose projects (repeatable; use the same ones as for `hopover scan`)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	r, err := selection.LoadReport(*rep)
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	ln, err := web.Listen(*addr)
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	opts := ui.Options{ReportPath: *rep, Out: *out, Sudo: os.Geteuid() == 0 && os.Getenv("SUDO_USER") != ""}
	if !*noScan && !canRescan(os.Geteuid()) {
		// A scan without root cannot read Docker: it would find no running containers and replace
		// the good report with that. Found in the rehearsal on two real VMs.
		*noScan = true
		opts.ScanOff = "Off because Hopover was started without root here, and a scan without root cannot see Docker. To scan again: stop it with Ctrl-C and start the same command with sudo."
		fmt.Fprintln(stderr, "hopover: \"Scan again\" is off because this is not running as root (a scan without root cannot see Docker). Run `sudo hopover scan` again, or start this with sudo.")
	}
	if !*noScan {
		opts.Scan = liveScan(dirs)
	}
	srv, err := ui.New(selection.Build(r), opts)
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	defer srv.Close()
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second}
	_, port, _ := net.SplitHostPort(ln.Addr().String())

	link := func() {
		t := srv.Auth().NewLink()
		fmt.Fprintf(stdout, "\n  Open this link in your browser (works once, expires in 10 minutes):\n\n    http://%s/?t=%s\n\n", ln.Addr(), t)
	}
	fmt.Fprintf(stdout, "Hopover selection page (OLD server), listening on localhost only (%s).\n", ln.Addr())
	web.PrintTunnel(stdout, port, "")
	link()
	web.PrintTunnelTrouble(stdout, port)
	fmt.Fprintf(stdout, "Lost the link, or the page says the session ended? Press Enter here for a new one (or run: kill -USR1 %d).\n", os.Getpid())
	fmt.Fprintf(stdout, "The selection will be saved to %s. Press Ctrl-C to stop.\n", *out)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	usr1 := make(chan os.Signal, 1)
	signal.Notify(usr1, syscall.SIGUSR1)
	enter := make(chan struct{}, 1)
	go func() { // a line on the terminal asks for a new link; EOF just stops listening
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			select {
			case enter <- struct{}{}:
			default:
			}
		}
	}()
	go func() {
		for {
			select {
			case <-usr1:
				link()
			case <-enter:
				link()
			case <-ctx.Done():
				sc, c := context.WithTimeout(context.Background(), 3*time.Second)
				hs.Shutdown(sc)
				c()
				return
			}
		}
	}()
	if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	if srv.Saved() {
		fmt.Fprintln(stdout, "Selection saved to", *out)
	} else {
		fmt.Fprintln(stdout, "Stopped; no selection was saved for the current scan.")
	}
	return 0
}

// liveScan is what "Scan again" runs: the same fixed, read-only scan as
// `hopover scan` with default limits. Nothing in it comes from the browser.
func liveScan(dirs []string) ui.ScanFunc {
	dirs = append([]string(nil), dirs...)
	return func(ctx context.Context) (*report.Report, error) {
		logf := func(string, ...any) {}
		return scan.Run(ctx, scan.Options{
			Root: "/", Collect: collect.DefaultOptions(), ComposeDirs: dirs, Version: version, Logf: logf,
			Runner: host.ExecRunner{Timeout: 60 * time.Second, Scrub: redact.Text, Logf: logf},
		})
	}
}

// canRescan: only root sees Docker, so only root may replace the report from the page.
func canRescan(euid int) bool { return euid == 0 }
