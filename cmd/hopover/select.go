package main

import (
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

	"github.com/aljaz-h/hopover/internal/selection"
	"github.com/aljaz-h/hopover/internal/ui"
)

// selectCmd serves the selection page. It reads the report and writes only
// the selection file; it never touches the server it describes.
func selectCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("select", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rep := fs.String("report", "hopover-report.json", "report written by `hopover scan`")
	out := fs.String("out", "hopover-selection.json", "where the selection is saved (mode 0600)")
	addr := fs.String("addr", "127.0.0.1:8484", "listen address; must be a loopback address (use an SSH tunnel from your computer)")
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
	ln, err := ui.Listen(*addr)
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	srv, err := ui.New(selection.Build(r), *out)
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	fmt.Fprintf(stdout, "Hopover selection page: http://%s/\n", ln.Addr())
	fmt.Fprintf(stdout, "Listening on localhost only. From your own computer, open a tunnel first:\n  ssh -L %s:127.0.0.1:%s <user>@<this-server>\nthen browse to http://127.0.0.1:%s/\n", port, port, port)
	fmt.Fprintf(stdout, "Selection will be saved to %s. Press Ctrl-C to stop.\n", *out)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sc, c := context.WithTimeout(context.Background(), 3*time.Second)
		defer c()
		hs.Shutdown(sc)
	}()
	if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	if srv.Saved() {
		fmt.Fprintln(stdout, "Selection saved to", *out)
	} else {
		fmt.Fprintln(stdout, "Stopped; no selection was saved.")
	}
	return 0
}
