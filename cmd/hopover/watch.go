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

	"github.com/aljaz-h/hopover/internal/ui"
	"github.com/aljaz-h/hopover/internal/watch"
)

// watchCmd serves the read-only progress page on the new server.
func watchCmd(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("watch", flag.ContinueOnError)
	fl.SetOutput(stderr)
	state := fl.String("state", "/var/lib/hopover", "state directory of the running migrate.sh")
	addr := fl.String("addr", "127.0.0.1:8585", "listen address; must be a loopback address (use an SSH tunnel from your computer)")
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	srv, err := watch.New(*state)
	if err != nil {
		fmt.Fprintf(stderr, "hopover: cannot read the state directory %s (run as root on the NEW server, after migrate.sh has started): %v\n", *state, err)
		return 1
	}
	ln, err := ui.Listen(*addr)
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 45 * time.Second}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	fmt.Fprintf(stdout, "Hopover progress page: http://%s/\nRead-only, localhost only. From your own computer: ssh -L %s:127.0.0.1:%s <user>@<new-server>  then open http://127.0.0.1:%s/\nPress Ctrl-C to stop watching; the migration is not affected.\n", ln.Addr(), port, port, port)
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
	return 0
}
