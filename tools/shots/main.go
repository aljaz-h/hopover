// Command shots serves the real selection page with a scripted "scan", for
// taking screenshots and driving browser tests. It never touches Docker or
// the host: the scan result comes from files you give it.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/aljaz-h/hopover/internal/report"
	"github.com/aljaz-h/hopover/internal/selection"
	"github.com/aljaz-h/hopover/internal/ui"
	"github.com/aljaz-h/hopover/internal/web"
)

func main() {
	rep := flag.String("report", "", "report to serve")
	out := flag.String("out", "selection.json", "selection file")
	addr := flag.String("addr", "127.0.0.1:0", "listen address")
	ctl := flag.String("ctl", "", "file whose content decides the next scan: ok | fail")
	next := flag.String("scan-report", "", "report the next successful scan returns")
	delay := flag.Duration("scan-delay", 4*time.Second, "how long the fake scan takes")
	fp := flag.String("fp", "", "fingerprint to show (empty: not readable)")
	noScan := flag.Bool("no-scan", false, "disable Scan again")
	ttl := flag.Duration("session-idle", 0, "session idle limit (0 = default)")
	flag.Parse()

	r, err := selection.LoadReport(*rep)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	auth := web.NewAuth()
	if *ttl > 0 {
		auth.Idle = *ttl
	}
	o := ui.Options{ReportPath: *rep, Out: *out, Auth: auth, Hostname: func() string { return r.Host.Hostname },
		Fingerprint: func() (string, bool) { return *fp, *fp != "" }}
	if !*noScan {
		o.Scan = func(ctx context.Context) (*report.Report, error) {
			select {
			case <-time.After(*delay):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			b, _ := os.ReadFile(*ctl)
			if strings.TrimSpace(string(b)) == "fail" {
				return nil, errors.New("docker: Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?")
			}
			var n report.Report
			nb, err := os.ReadFile(*next)
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(nb, &n); err != nil {
				return nil, err
			}
			return &n, nil
		}
	}
	srv, err := ui.New(selection.Build(r), o)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ln, err := web.Listen(*addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("BASE http://%s\n", ln.Addr())
	fmt.Printf("LINK http://%s/?t=%s\n", ln.Addr(), srv.Auth().NewLink())
	go func() {
		// "new-link" on stdin prints another link, like pressing Enter in hopover select.
		var l string
		for {
			if _, err := fmt.Scanln(&l); err != nil {
				return
			}
			fmt.Printf("LINK http://%s/?t=%s\n", ln.Addr(), srv.Auth().NewLink())
		}
	}()
	http.Serve(ln, srv.Handler())
}
