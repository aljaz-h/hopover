package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/aljaz-h/hopover/internal/npmapi"
	"github.com/aljaz-h/hopover/internal/review"
	"github.com/aljaz-h/hopover/internal/selection"
)

const reviewUsage = `Usage:
  hopover review plan  [flags]   look for the old IPs/domains in the copied config on THIS (new) server; changes nothing
  hopover review apply [flags]   apply only the changes you approve, after showing each before/after
  hopover review undo  [flags]   restore what apply changed

Run "hopover review plan -h" for the flags.
`

func reviewCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, reviewUsage)
		return 1
	}
	switch args[0] {
	case "plan":
		return reviewPlan(args[1:], stdout, stderr)
	case "apply":
		return reviewApply(args[1:], stdin, stdout, stderr)
	case "undo":
		return reviewUndo(args[1:], stdout, stderr)
	}
	fmt.Fprint(stderr, reviewUsage)
	return 1
}

// npmClient logs in with credentials from a 0600 file or the environment. They
// are never taken from the command line (visible in ps) and never printed.
func npmClient(url, credFile string) (review.NPM, error) {
	if url == "" {
		return nil, nil
	}
	email, pw := os.Getenv("HOPOVER_NPM_EMAIL"), os.Getenv("HOPOVER_NPM_PASSWORD")
	if credFile != "" {
		fi, err := os.Lstat(credFile)
		if err != nil {
			return nil, err
		}
		if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 {
			return nil, fmt.Errorf("%s must be a regular file readable by its owner only (chmod 600)", credFile)
		}
		b, err := os.ReadFile(credFile)
		if err != nil {
			return nil, err
		}
		ls := strings.Split(strings.TrimRight(string(b), "\r\n"), "\n")
		if len(ls) < 2 {
			return nil, errors.New("the credentials file needs the admin email on line 1 and the password on line 2")
		}
		email, pw = strings.TrimSpace(ls[0]), strings.TrimRight(ls[1], "\r")
	}
	if email == "" || pw == "" {
		return nil, errors.New("Nginx Proxy Manager login needed: use --npm-credentials-file (mode 600: email on line 1, password on line 2) or set HOPOVER_NPM_EMAIL and HOPOVER_NPM_PASSWORD")
	}
	c, err := npmapi.New(url, nil)
	if err != nil {
		return nil, err
	}
	if err := c.Login(email, pw); err != nil {
		return nil, err
	}
	return c, nil
}

func reviewPlan(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("review plan", flag.ContinueOnError)
	fl.SetOutput(stderr)
	rep := fl.String("report", "hopover-report.json", "report written by `hopover scan` on the old server")
	selp := fl.String("selection", "hopover-selection.json", "selection written by `hopover select`")
	root := fl.String("root", "/", "files are read under this root (default: this server)")
	out := fl.String("out", "hopover-changes.json", "where the plan is written (mode 0600)")
	new4 := fl.String("new-ipv4", "", "this server's new public IPv4 address (required when the old server had one)")
	new6 := fl.String("new-ipv6", "", "this server's new public IPv6 address")
	url := fl.String("npm-url", "", "Nginx Proxy Manager admin API on this server, e.g. http://127.0.0.1:81 (loopback only)")
	cred := fl.String("npm-credentials-file", "", "file with the NPM admin email (line 1) and password (line 2), mode 600")
	var oldIPs, doms multi
	fl.Var(&oldIPs, "old-ip", "an extra old IP to look for (repeatable); the report's public addresses are always used")
	fl.Var(&doms, "domain", "optional domain change old.example=new.example (repeatable); subdomains follow")
	if err := fl.Parse(args); err != nil {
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
	sf, err := selection.LoadSelection(*selp)
	if err != nil || sf.ReportTime != r.GeneratedAt {
		fmt.Fprintln(stderr, "hopover: the selection is missing or from a different scan; run `hopover select` again")
		return 1
	}
	var pairs []review.Pair
	for _, d := range doms {
		a, b, ok := strings.Cut(d, "=")
		if !ok {
			fmt.Fprintf(stderr, "hopover: --domain wants old.example=new.example, got %q\n", d)
			return 1
		}
		pairs = append(pairs, review.Pair{Old: strings.TrimSpace(a), New: strings.TrimSpace(b)})
	}
	api, err := npmClient(*url, *cred)
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	p, err := review.Build(review.Options{Report: r, Selected: sf.Selected, Root: *root, OldIPs: oldIPs, NewIPv4: *new4, NewIPv6: *new6,
		Domains: pairs, NPM: api, NPMURL: *url, FirstID: review.NextID(*out + ".applied.json")})
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	if err := p.Write(*out); err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	printPlan(stdout, p)
	fmt.Fprintf(stdout, "\nPlan written to %s. Nothing has been changed.\nApply what you approve with:  hopover review apply --plan %s\n", *out, *out)
	return 0
}

func printPlan(w io.Writer, p *review.Plan) {
	for _, n := range p.Notes {
		fmt.Fprintln(w, "note:", n)
	}
	if len(p.Changes) == 0 {
		fmt.Fprintln(w, "\nNo old addresses or domains were found in the reviewed config.")
	}
	for _, c := range p.Changes {
		printChange(w, c)
	}
	var manual int
	for _, c := range p.Changes {
		if !c.Applicable {
			manual++
		}
	}
	if manual > 0 {
		fmt.Fprintf(w, "\n%d change(s) are marked MANUAL: Hopover will not apply them.\n", manual)
	}
	if len(p.DNS) > 0 {
		fmt.Fprintln(w, "\nDNS records to set at your DNS provider (Hopover never changes DNS):")
		for _, d := range p.DNS {
			fmt.Fprintf(w, "  %-40s %-5s %s\n", d.Name, d.Type, d.Value)
		}
	}
}

func printChange(w io.Writer, c review.Change) {
	var b, a string
	json.Unmarshal(c.Before, &b)
	json.Unmarshal(c.After, &a)
	if b == "" && a == "" {
		b, a = strings.TrimSpace(string(c.Before)), strings.TrimSpace(string(c.After))
	}
	if c.Kind == "file" {
		fmt.Fprintf(w, "\n%s  %s:%d  (%s)\n", c.ID, c.File, c.Line, c.Reason)
		fmt.Fprintf(w, "  - %s\n  + %s\n", b, a)
	} else {
		fmt.Fprintf(w, "\n%s  Nginx Proxy Manager %s #%d %s  %s  (%s)\n", c.ID, c.NPMKind, c.NPMID, c.Name, c.Field, c.Reason)
		fmt.Fprintf(w, "  - %s\n  + %s\n", b, a)
	}
	if !c.Applicable {
		fmt.Fprintf(w, "  MANUAL: %s\n", c.Manual)
	}
}

func reviewApply(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("review apply", flag.ContinueOnError)
	fl.SetOutput(stderr)
	planp := fl.String("plan", "hopover-changes.json", "plan written by `hopover review plan`")
	approve := fl.String("approve", "", "comma-separated change ids you have read and approve (default: ask for each one)")
	cred := fl.String("npm-credentials-file", "", "NPM admin credentials file (mode 600)")
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	p, err := review.LoadPlan(*planp)
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	var ids []string
	var api review.NPM
	if *approve != "" {
		for _, id := range strings.Split(*approve, ",") {
			if id = strings.TrimSpace(id); id != "" {
				ids = append(ids, id)
			}
		}
	} else {
		if f, ok := stdin.(*os.File); ok {
			if fi, err := f.Stat(); err != nil || fi.Mode()&os.ModeCharDevice == 0 {
				fmt.Fprintln(stderr, "hopover: not a terminal: pass --approve c001,c002 with the ids you have read in the plan")
				return 1
			}
		}
		// Log in before asking anything: a missing or wrong login must not surface only after the
		// person has answered the first questions.
		for _, c := range p.Changes {
			if c.Kind == "npm" && c.Applicable {
				if api, err = npmClient(p.NPMURL, *cred); err != nil || api == nil {
					if err == nil {
						err = errors.New("the plan has no --npm-url")
					}
					fmt.Fprintln(stderr, "hopover:", err)
					fmt.Fprintln(stderr, "hopover: nothing was asked and nothing was changed. Fix the login and run it again, or apply only the file changes with --approve (ids from the plan).")
					return 1
				}
				break
			}
		}
		ids = askEach(p, stdin, stdout)
	}
	if len(ids) == 0 {
		fmt.Fprintln(stdout, "Nothing approved; nothing changed.")
		return 0
	}
	for _, c := range p.Changes {
		for _, id := range ids {
			if c.ID == id && c.Kind == "npm" && api == nil {
				if api, err = npmClient(p.NPMURL, *cred); err != nil || api == nil {
					if err == nil {
						err = errors.New("the plan has no --npm-url")
					}
					fmt.Fprintln(stderr, "hopover:", err)
					return 1
				}
			}
		}
	}
	res, err := review.Apply(p, ids, api, *planp+".applied.json")
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	for _, id := range res.Applied {
		fmt.Fprintln(stdout, "applied", id)
	}
	code := 0
	for id, e := range res.Failed {
		fmt.Fprintf(stdout, "NOT applied %s: %v\n", id, e)
		code = 2
	}
	if len(res.Applied) > 0 {
		fmt.Fprintf(stdout, "\nOriginal files are kept next to the changed ones as *.hopover-bak. Undo with: hopover review undo --plan %s\n", *planp)
	}
	return code
}

func askEach(p *review.Plan, stdin io.Reader, stdout io.Writer) []string {
	in := bufio.NewReader(stdin)
	var ids []string
	all := false
	for _, c := range p.Changes {
		if !c.Applicable {
			continue
		}
		printChange(stdout, c)
		if all {
			ids = append(ids, c.ID)
			continue
		}
		fmt.Fprint(stdout, "Apply this change? [y]es / [n]o / [a]ll the rest / [q]uit: ")
		ans, err := in.ReadString('\n')
		if err != nil {
			break
		}
		switch strings.ToLower(strings.TrimSpace(ans)) {
		case "y", "yes":
			ids = append(ids, c.ID)
		case "a", "all":
			all = true
			ids = append(ids, c.ID)
		case "q", "quit":
			return ids
		}
	}
	return ids
}

func reviewUndo(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("review undo", flag.ContinueOnError)
	fl.SetOutput(stderr)
	planp := fl.String("plan", "hopover-changes.json", "plan that was applied")
	root := fl.String("root", "", "files are under this root (default: the root recorded in the plan; a different value is refused)")
	cred := fl.String("npm-credentials-file", "", "NPM admin credentials file (mode 600)")
	if err := fl.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	p, err := review.LoadPlan(*planp)
	if err != nil {
		fmt.Fprintln(stderr, "hopover:", err)
		return 1
	}
	if *root != "" && *root != p.Root {
		fmt.Fprintf(stderr, "hopover: this plan was made for root %q, not %q; undo uses the plan's own root\n", p.Root, *root)
		return 1
	}
	api, err := npmClient(p.NPMURL, *cred)
	if err != nil && p.NPMURL != "" {
		fmt.Fprintln(stderr, "hopover: (Nginx Proxy Manager changes cannot be undone:", err.Error()+")")
		api = nil
	}
	done, errs := review.Undo(p.Root, api, *planp+".applied.json")
	for _, id := range done {
		fmt.Fprintln(stdout, "restored", id)
	}
	for _, e := range errs {
		fmt.Fprintln(stdout, "NOT restored:", e)
	}
	if len(errs) > 0 {
		return 2
	}
	return 0
}
