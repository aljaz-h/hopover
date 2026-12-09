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
	"strings"
	"syscall"
	"time"

	"github.com/aljaz-h/hopover/internal/review"
	"github.com/aljaz-h/hopover/internal/selection"
	"github.com/aljaz-h/hopover/internal/watch"
	"github.com/aljaz-h/hopover/internal/web"
)

// watchCmd serves the page on the new server: progress, config review, cutover approval, finish.
func watchCmd(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("watch", flag.ContinueOnError)
	fl.SetOutput(stderr)
	state := fl.String("state", "/var/lib/hopover", "state directory of the running migrate.sh")
	addr := fl.String("addr", "127.0.0.1:8585", "listen address; must be a loopback address (use an SSH tunnel from your computer)")
	rep := fl.String("report", "", "report written by `hopover scan` (turns on the config review)")
	selp := fl.String("selection", "", "selection written by `hopover select` (turns on the config review)")
	plan := fl.String("plan", "hopover-changes.json", "where the config review plan is kept (mode 0600)")
	new4 := fl.String("new-ipv4", "", "this server's new public IPv4 address (for the config review)")
	new6 := fl.String("new-ipv6", "", "this server's new public IPv6 address")
	npmURL := fl.String("npm-url", "", "Nginx Proxy Manager admin API on this server, e.g. http://127.0.0.1:81 (loopback only)")
	cred := fl.String("npm-credentials-file", "", "file with the NPM admin email (line 1) and password (line 2), mode 600")
	pairOn := fl.Bool("pair", false, "turn on the pairing panel: a one-time code lets the old server send its report and live container states (opens a TCP port only while a code is live)")
	pairAddr := fl.String("pair-addr", ":8686", "address the pairing port listens on while a code is live")
	var oldIPs, doms multi
	fl.Var(&oldIPs, "old-ip", "an extra old IP to look for (repeatable)")
	fl.Var(&doms, "domain", "optional domain change old.example=new.example (repeatable)")
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	opts := watch.Options{Auth: web.NewAuth(), PairHost: *new4}
	if *pairOn {
		dest := *rep
		if dest == "" {
			dest = "hopover-report.json"
		}
		opts.Pair = newHub(*pairAddr, dest)
		defer opts.Pair.Stop()
	}
	opts.Review = &watch.Review{PlanPath: *plan}
	if *rep != "" && *selp != "" {
		pairs, err := parsePairs(doms)
		if err != nil {
			fmt.Fprintln(stderr, "hopover:", err)
			return 1
		}
		opts.Review.Build = func(ctx context.Context) (*review.Plan, error) {
			r, err := selection.LoadReport(*rep)
			if err != nil {
				return nil, err
			}
			sf, err := selection.LoadSelection(*selp)
			if err != nil || sf.ReportTime != r.GeneratedAt {
				return nil, errors.New("the selection is missing or from a different scan; run `hopover select` again")
			}
			api, err := npmClient(*npmURL, *cred)
			if err != nil {
				return nil, err
			}
			return review.Build(review.Options{Report: r, Selected: sf.Selected, Root: "/", OldIPs: oldIPs, NewIPv4: *new4, NewIPv6: *new6,
				Domains: pairs, NPM: api, NPMURL: *npmURL, FirstID: review.NextID(*plan + ".applied.json")})
		}
	} else if *rep != "" || *selp != "" {
		fmt.Fprintln(stderr, "hopover: give both --report and --selection to build the config review from this page")
		return 1
	}
	if *npmURL != "" {
		opts.Review.NPM = func() (review.NPM, error) { return npmClient(*npmURL, *cred) }
	}
	srv, err := watch.NewWith(*state, opts)
	if err != nil {
		fmt.Fprintf(stderr, "hopover: cannot read the state directory %s (run as root on the NEW server, after migrate.sh has started): %v\n", *state, err)
		return 1
	}
	ln, err := web.Listen(*addr)
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 120 * time.Second}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	link := func() {
		t := srv.Auth().NewLink()
		fmt.Fprintf(stdout, "\n  Open this link in your browser (works once, expires in 10 minutes):\n\n    http://%s/?t=%s\n\n", ln.Addr(), t)
	}
	fmt.Fprintf(stdout, "Hopover page for the new server, listening on localhost only (%s).\n", ln.Addr())
	fmt.Fprintf(stdout, "From your own computer, open a tunnel first:\n  ssh -L %s:127.0.0.1:%s <user>@<this-server>\nthen open the link below in your computer's browser.\n", port, port)
	link()
	fmt.Fprintf(stdout, "Lost the link, or the page says the session ended? Press Enter here for a new one (or run: kill -USR1 %d).\n", os.Getpid())
	if *pairOn {
		fmt.Fprintf(stdout, "Pairing is available on the page. Nothing listens on %s until you open it there; it closes again when you press Close or the code is used up.\n", *pairAddr)
	}
	fmt.Fprintln(stdout, "The page can answer the script's cutover question for the run that is active; the terminal still works too. Press Ctrl-C to stop the page; the migration is not affected.")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	usr1 := make(chan os.Signal, 1)
	signal.Notify(usr1, syscall.SIGUSR1)
	enter := make(chan struct{}, 1)
	go func() {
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
	return 0
}

func parsePairs(doms []string) ([]review.Pair, error) {
	var pairs []review.Pair
	for _, d := range doms {
		a, b, ok := strings.Cut(d, "=")
		if !ok {
			return nil, fmt.Errorf("--domain wants old.example=new.example, got %q", d)
		}
		pairs = append(pairs, review.Pair{Old: strings.TrimSpace(a), New: strings.TrimSpace(b)})
	}
	return pairs, nil
}
