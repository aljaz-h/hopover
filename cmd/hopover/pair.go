package main

import (
	"bufio"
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

	"github.com/aljaz-h/hopover/internal/host"
	"github.com/aljaz-h/hopover/internal/pair"
	"github.com/aljaz-h/hopover/internal/redact"
)

const pairUsage = `Usage:
  hopover pair start [flags]   NEW server: open the pairing port, print a one-time code, receive the report
  hopover pair join  [flags]   OLD server: paste the code; sends the report and read-only status to the new server

Pairing carries only the scan report and container states, from old to new. The old server
never runs anything the new one sends. Run "hopover pair start -h" or "hopover pair join -h".
`

func pairCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, pairUsage)
		return 1
	}
	switch args[0] {
	case "start":
		return pairStart(args[1:], stdout, stderr)
	case "join":
		return pairJoin(args[1:], stdin, stdout, stderr)
	}
	fmt.Fprint(stderr, pairUsage)
	return 1
}

// newHub builds the listening side shared by `pair start` and `watch --pair`.
func newHub(addr, reportDest string) *pair.Hub {
	return pair.NewHub(pair.HubConfig{Addr: addr, Host: pair.Hostname(),
		OnReport: func(b []byte, _ pair.PeerInfo) (pair.Ack, error) { return pair.StoreReport(reportDest, b) }})
}

func printOffer(w io.Writer, o pair.Offer) {
	fmt.Fprintf(w, `
  Pairing is open on port %s for 10 minutes. Open that TCP port on this server's firewall,
  and close it again afterwards. The code works once.

  On the OLD server run:   sudo hopover pair join --to %s:%s

  and paste this code when asked:

    %s

  This server's certificate fingerprint (the old server shows the same one):
    %s

`, o.Port, "<this-server-ip>", o.Port, o.Code, o.Fingerprint)
}

func pairStart(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("pair start", flag.ContinueOnError)
	fl.SetOutput(stderr)
	addr := fl.String("addr", ":8686", "address to listen on while pairing is open")
	port := fl.String("port", "", "TCP port to listen on (same as --addr :PORT)")
	rep := fl.String("report", "hopover-report.json", "where a received report is written (never replaces an existing file)")
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	if *port != "" {
		*addr = ":" + *port
	}
	hub := newHub(*addr, *rep)
	o, err := hub.Start()
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	defer hub.Stop()
	printOffer(stdout, o)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fmt.Fprintln(stdout, "Waiting for the old server. Press Ctrl-C to stop (this closes the port).")
	var last string
	for ctx.Err() == nil {
		s := hub.Snapshot()
		line := describe(s)
		if line != last {
			fmt.Fprintf(stdout, "%s  %s\n", time.Now().Format("15:04:05"), line)
			last = line
		}
		if s.State == "off" {
			fmt.Fprintln(stdout, "Pairing is closed:", s.Reason)
			return 1
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	return 0
}

func describe(s pair.Snapshot) string {
	var b strings.Builder
	switch s.State {
	case "waiting":
		b.WriteString("waiting for the code to be used")
	case "paired", "quiet":
		fmt.Fprintf(&b, "old server %q (%s) is %s", s.Peer.Host, s.Peer.Remote, map[string]string{"paired": "connected", "quiet": "QUIET (no message for a while)"}[s.State])
		if s.Phase != "" {
			fmt.Fprintf(&b, ", %s", s.Phase)
		}
		fmt.Fprintf(&b, ", %d containers", len(s.Containers))
	default:
		return "closed"
	}
	if s.Report != nil {
		if s.Report.OK {
			fmt.Fprintf(&b, "; report saved to %s", s.Report.Path)
			if s.Report.Note != "" {
				fmt.Fprintf(&b, " (%s)", s.Report.Note)
			}
		} else {
			fmt.Fprintf(&b, "; report REFUSED: %s", s.Report.Note)
		}
	}
	return b.String()
}

// readCode never takes the code from the command line, where ps would show it.
func readCode(file string, stdin io.Reader, stderr io.Writer) (string, error) {
	if file != "" {
		b, err := os.ReadFile(file)
		return strings.TrimSpace(string(b)), err
	}
	if c := os.Getenv("HOPOVER_PAIR_CODE"); c != "" {
		return c, nil
	}
	fmt.Fprint(stderr, "Paste the pairing code shown on the new server, then press Enter: ")
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("no code given")
	}
	return strings.TrimSpace(line), nil
}

func pairJoin(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("pair join", flag.ContinueOnError)
	fl.SetOutput(stderr)
	to := fl.String("to", "", "address of the new server's pairing port, e.g. 203.0.113.9:8686")
	rep := fl.String("report", "", "a report written by `hopover scan` to send to the new server")
	cf := fl.String("code-file", "", "read the code from this file (default: HOPOVER_PAIR_CODE, or you are asked)")
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	if *to == "" {
		fmt.Fprintln(stderr, "hopover: --to HOST:PORT is required (the new server's address and the port `pair start` printed)")
		return 1
	}
	if _, _, err := net.SplitHostPort(*to); err != nil {
		fmt.Fprintln(stderr, "hopover: --to wants HOST:PORT, for example 203.0.113.9:8686")
		return 1
	}
	code, err := readCode(*cf, stdin, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	var report []byte
	if *rep != "" {
		if report, err = os.ReadFile(*rep); err != nil {
			fmt.Fprintln(stderr, "hopover:", err)
			return 1
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runAgent(ctx, *to, code, report, nil, nil, stdout, stderr)
}

// runAgent pairs and then reports status until interrupted. reports delivers a report that is
// produced after pairing (see `scan --pair-to`).
func runAgent(ctx context.Context, to, code string, report []byte, reports <-chan []byte, scanning *atomic.Bool, stdout, stderr io.Writer) int {
	if os.Geteuid() != 0 {
		fmt.Fprintln(stderr, "hopover: not running as root: container states may be unavailable")
	}
	logf := func(f string, a ...any) { fmt.Fprintf(stderr, "hopover: "+f+"\n", a...) }
	docker := pair.DockerStatus(host.ExecRunner{Timeout: 20 * time.Second, Scrub: redact.Text, Logf: func(string, ...any) {}})
	err := pair.Agent(ctx, pair.AgentConfig{Addr: to, Code: code, Host: pair.Hostname(), Report: report, Reports: reports,
		Collect: func(ctx context.Context) pair.Status {
			st := docker(ctx)
			if scanning != nil && scanning.Load() {
				st.Phase = "scanning"
			}
			return st
		},
		Logf: logf,
		OnPaired: func(h, fp string) {
			fmt.Fprintf(stdout, "Paired with the new server %q. Its certificate fingerprint is\n  %s\nIt must be the same one the new server printed. Sending container states only (read-only).\nPress Ctrl-C to stop.\n", h, fp)
		},
		OnAck: func(a pair.Ack) {
			if a.OK {
				fmt.Fprintf(stdout, "The new server saved the report as %s. %s\n", a.Path, a.Note)
			} else {
				fmt.Fprintf(stdout, "The new server refused the report: %s\n", a.Note)
			}
		}})
	if errors.Is(err, pair.ErrClosedByNew) {
		fmt.Fprintln(stdout, "Pairing was closed on the new server. Nothing more is sent.")
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	return 0
}
