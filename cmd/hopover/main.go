// Command hopover scans a server and reports what has to move to a new one.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/host"
	"github.com/aljaz-h/hopover/internal/redact"
	"github.com/aljaz-h/hopover/internal/render"
	"github.com/aljaz-h/hopover/internal/report"
	"github.com/aljaz-h/hopover/internal/scan"
)

var version = "0.1.0-dev"

const usage = `Hopover %s: makes moving from one VPS to another easy.

Usage:
  hopover scan [flags]    read-only scan of this server; prints a summary and writes a JSON report
  hopover select [flags]  choose what to move in a browser page on localhost; writes a selection file
  hopover generate [flags] write the migration script (runs on the NEW server) from a report and selection
  hopover review plan|apply|undo   find old IPs/domains in the copied config on the new server and change them only after you approve
  hopover pair start|join  link the old and new server with a one-time code (report and read-only status go old to new)
  hopover watch [flags]   read-only live progress page for a running migrate.sh (on the new server, localhost only)
  hopover allowlist       print every command the scan is allowed to run
  hopover version

Run "hopover scan -h" or "hopover select -h" for the flags.
`

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(stderr, usage, version)
		return 1
	}
	switch args[0] {
	case "scan":
		return scanCmd(args[1:], stdout, stderr)
	case "select":
		return selectCmd(args[1:], stdout, stderr)
	case "generate":
		return generateCmd(args[1:], stdout, stderr)
	case "review":
		return reviewCmd(args[1:], os.Stdin, stdout, stderr)
	case "pair":
		return pairCmd(args[1:], os.Stdin, stdout, stderr)
	case "watch":
		return watchCmd(args[1:], stdout, stderr)
	case "allowlist":
		for _, l := range host.Allowed() {
			fmt.Fprintln(stdout, l)
		}
		return 0
	case "version", "--version":
		fmt.Fprintln(stdout, "hopover", version)
		return 0
	case "help", "-h", "--help":
		fmt.Fprintf(stdout, usage, version)
		return 0
	}
	fmt.Fprintf(stderr, "unknown command %q\n\n", args[0])
	fmt.Fprintf(stderr, usage, version)
	return 1
}

func scanCmd(args []string, stdout, stderr io.Writer) int {
	d := collect.DefaultOptions()
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", "/", "scan this directory as if it were the server's root; when not '/', NO commands are run (files only)")
	out := fs.String("out", "hopover-report.json", "JSON report path ('-' = do not write a file)")
	format := fs.String("format", "text", "what to print on stdout: text or json")
	noSizes := fs.Bool("no-sizes", false, "skip disk usage measurement (du) of volumes and mounts")
	verbose := fs.Bool("verbose", false, "log every command and skipped item to stderr (secrets scrubbed)")
	maxDepth := fs.Int("max-depth", d.MaxDepth, "directory depth limit when searching")
	maxEntries := fs.Int("max-entries", d.MaxEntries, "entries visited per search root before giving up on it")
	maxFile := fs.Int64("max-file-bytes", d.MaxFileBytes, "largest script/config file that is read")
	timeout := fs.Duration("size-timeout", d.SizeTimeout, "time limit for measuring one path")
	pairTo := fs.String("pair-to", "", "after the scan, send the report to the new server and keep reporting container states (HOST:PORT of `hopover pair start`; the code is asked for, never given on the command line)")
	var dirs multi
	fs.Var(&dirs, "compose-dir", "extra directory to search for Compose projects (repeatable); default search roots: "+strings.Join(d.SearchRoots, " "))
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	if *format != "text" && *format != "json" {
		fmt.Fprintln(stderr, "--format must be text or json")
		return 1
	}
	d.NoSizes, d.MaxDepth, d.MaxEntries, d.MaxFileBytes, d.SizeTimeout = *noSizes, *maxDepth, *maxEntries, *maxFile, *timeout

	logf := func(format string, a ...any) {}
	if *verbose {
		logf = func(format string, a ...any) { fmt.Fprintf(stderr, "hopover: "+format+"\n", a...) }
	}
	if *root == "/" && os.Geteuid() != 0 {
		fmt.Fprintln(stderr, "hopover: not running as root: some sections will be marked partial (Docker volumes, other users' crontabs, process names)")
	}
	if *root == "/" {
		fmt.Fprintln(stderr, "hopover: read-only scan of this server (see 'hopover allowlist' for the exact commands it may run)")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var reports chan []byte
	var scanning atomic.Bool
	agentDone := make(chan int, 1)
	if *pairTo != "" {
		if _, _, err := net.SplitHostPort(*pairTo); err != nil {
			fmt.Fprintln(stderr, "hopover: --pair-to wants HOST:PORT, for example 203.0.113.9:8686")
			return 1
		}
		code, err := readCode("", os.Stdin, stderr)
		if err != nil {
			fmt.Fprintln(stderr, "hopover:", err)
			return 1
		}
		reports = make(chan []byte, 1)
		scanning.Store(true)
		go func() { agentDone <- runAgent(ctx, *pairTo, code, nil, reports, &scanning, stdout, stderr) }()
	}
	rep, err := scan.Run(ctx, scan.Options{
		Root: *root, Collect: d, ComposeDirs: dirs, Version: version, Logf: logf,
		Runner: host.ExecRunner{Timeout: 60 * time.Second, Scrub: redact.Text, Logf: logf},
	})
	if err != nil {
		fmt.Fprintf(stderr, "hopover: scan failed: %v\n", err)
		return 1
	}
	if *out != "-" {
		if err := report.Write(*out, rep); err != nil {
			fmt.Fprintf(stderr, "hopover: cannot write report: %v\n", err)
			return 1
		}
		fmt.Fprintf(stderr, "hopover: report written to %s (mode 0600; it contains paths, names and IPs, but no secret values)\n", *out)
	}
	if *format == "json" {
		b, _ := report.JSON(rep)
		stdout.Write(append(b, '\n'))
	} else {
		render.Text(stdout, rep, 40)
	}
	if reports != nil {
		if b, err := report.JSON(rep); err == nil {
			reports <- b
		}
		scanning.Store(false)
		fmt.Fprintln(stderr, "hopover: report handed to the pairing link; it keeps reporting container states until you press Ctrl-C")
		code := <-agentDone
		if code != 0 {
			return code
		}
	}
	if len(rep.Scan.Partial) > 0 {
		return 2
	}
	return 0
}
