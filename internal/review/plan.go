package review

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/aljaz-h/hopover/internal/host"
	"github.com/aljaz-h/hopover/internal/migrate"
	"github.com/aljaz-h/hopover/internal/npmapi"
	"github.com/aljaz-h/hopover/internal/redact"
	"github.com/aljaz-h/hopover/internal/report"
)

const SchemaVersion = 1

type Pair struct {
	Old string `json:"old"`
	New string `json:"new"`
}

// Change is one proposed edit with its before and after text.
type Change struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`   // file | npm
	Reason string `json:"reason"` // ip | domain
	// file changes
	File string `json:"file,omitempty"`
	Line int    `json:"line,omitempty"`
	// Nginx Proxy Manager changes
	NPMKind string `json:"npm_kind,omitempty"`
	NPMID   int    `json:"npm_id,omitempty"`
	Field   string `json:"field,omitempty"`
	Name    string `json:"name,omitempty"`

	Before json.RawMessage `json:"before"`
	After  json.RawMessage `json:"after"`

	Applicable bool   `json:"applicable"`
	Manual     string `json:"manual,omitempty"` // why it is not applied automatically
}

type DNSRecord struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Value string `json:"value"`
}

type Plan struct {
	SchemaVersion int         `json:"schema_version"`
	CreatedAt     string      `json:"created_at"`
	Root          string      `json:"root"`
	IPs           []Pair      `json:"ip_changes"`
	Domains       []Pair      `json:"domain_changes"`
	NPMURL        string      `json:"npm_url,omitempty"`
	Changes       []Change    `json:"changes"`
	DNS           []DNSRecord `json:"dns_records"`
	Notes         []string    `json:"notes"`
}

// NPM is the part of the NPM client the planner and applier use.
type NPM interface {
	List(kind string) ([]map[string]any, error)
	Get(kind string, id int) (map[string]any, error)
	Patch(kind string, id int, fields map[string]any) error
}

var _ NPM = (*npmapi.Client)(nil)

// Options for Build.
type Options struct {
	Report    *report.Report
	Selected  []string
	Root      string // "/" on the new server; a mounted copy in tests
	OldIPs    []string
	NewIPv4   string
	NewIPv6   string
	Domains   []Pair
	NPM       NPM    // nil: skip Nginx Proxy Manager
	NPMURL    string // recorded in the plan
	MaxBytes  int64
	MaxDepth  int
	MaxFiles  int
	ExtraDirs []string
	// FirstID is the number of the first change (default 1). A new plan made while earlier changes
	// are still applied continues after them, so an id never means two different changes.
	FirstID int
}

// Roots lists the folders on the new server whose files are reviewed.
func Roots(r *report.Report, sel []string) []string {
	s := map[string]bool{}
	for _, id := range sel {
		s[id] = true
	}
	set := map[string]bool{}
	add := func(p string) {
		if migrate.Copyable(p) {
			set[p] = true
		}
	}
	for _, p := range r.ComposeProjects {
		if !s[p.ID] || p.ManagedBy == "portainer" {
			continue
		}
		add(p.WorkingDir)
		for _, sv := range p.Services {
			for _, m := range sv.Mounts {
				if m.Type == "bind" && m.Exists {
					add(m.Source)
				}
			}
		}
	}
	var out []string
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	var res []string
	for _, p := range out {
		covered := false
		for _, o := range res {
			if p == o || strings.HasPrefix(p, o+"/") {
				covered = true
			}
		}
		if !covered {
			res = append(res, p)
		}
	}
	return res
}

func raw(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

// Build scans and proposes changes. It reads files and (optionally) lists
// Nginx Proxy Manager objects; it changes nothing.
func Build(o Options) (*Plan, error) {
	if o.Root == "" {
		o.Root = "/"
	}
	if o.MaxBytes == 0 {
		o.MaxBytes = 1 << 20
	}
	if o.MaxDepth == 0 {
		o.MaxDepth = 8
	}
	if o.MaxFiles == 0 {
		o.MaxFiles = 50000
	}
	p := &Plan{SchemaVersion: SchemaVersion, CreatedAt: time.Now().UTC().Format(time.RFC3339), Root: o.Root, NPMURL: o.NPMURL,
		Changes: []Change{}, DNS: []DNSRecord{}, Notes: []string{}, Domains: o.Domains, IPs: []Pair{}}

	// IP pairs: every old public address of the old server needs a new one.
	var old4, old6 []string
	seen := map[string]bool{}
	addOld := func(ip string) {
		ip = NormIP(ip)
		if ip == "" || seen[ip] {
			return
		}
		seen[ip] = true
		if strings.Contains(ip, ":") {
			old6 = append(old6, ip)
		} else {
			old4 = append(old4, ip)
		}
	}
	for _, a := range o.Report.Host.Addresses {
		if a.Kind == "public" {
			addOld(a.Address)
		}
	}
	for _, ip := range o.OldIPs {
		if NormIP(ip) == "" {
			return nil, fmt.Errorf("--old-ip %q is not an IP address", ip)
		}
		addOld(ip)
	}
	n4, n6 := NormIP(o.NewIPv4), NormIP(o.NewIPv6)
	if o.NewIPv4 != "" && (n4 == "" || strings.Contains(n4, ":")) {
		return nil, fmt.Errorf("--new-ipv4 %q is not an IPv4 address", o.NewIPv4)
	}
	if o.NewIPv6 != "" && (n6 == "" || !strings.Contains(n6, ":")) {
		return nil, fmt.Errorf("--new-ipv6 %q is not an IPv6 address", o.NewIPv6)
	}
	if len(old4) > 0 && n4 == "" {
		return nil, fmt.Errorf("the old server has the public IPv4 address %s: the IP changes on every migration, so pass --new-ipv4", old4[0])
	}
	for _, ip := range old4 {
		p.IPs = append(p.IPs, Pair{ip, n4})
	}
	if len(old6) > 0 && n6 == "" {
		p.Notes = append(p.Notes, fmt.Sprintf("the old server has the public IPv6 address %s but no --new-ipv6 was given: IPv6 addresses are left as they are and AAAA records must be removed or updated by you", old6[0]))
	} else {
		for _, ip := range old6 {
			p.IPs = append(p.IPs, Pair{ip, n6})
		}
	}
	if len(p.IPs) == 0 && len(p.Domains) == 0 {
		return nil, fmt.Errorf("nothing to look for: the report lists no public address and no --old-ip or --domain was given")
	}
	for _, d := range p.Domains {
		if d.Old == "" || d.New == "" || strings.ContainsAny(d.Old+d.New, " /:@") {
			return nil, fmt.Errorf("--domain wants old.example=new.example, got %q=%q", d.Old, d.New)
		}
	}

	rewrite := func(s string) (string, bool) {
		out, changed := s, false
		for _, pr := range p.IPs {
			var n int
			out, n = ReplaceIP(out, pr.Old, pr.New)
			changed = changed || n > 0
		}
		for _, pr := range p.Domains {
			var n int
			out, n = ReplaceDomain(out, pr.Old, pr.New)
			changed = changed || n > 0
		}
		return out, changed
	}
	reason := func(before, after string) string {
		for _, pr := range p.IPs {
			if _, n := ReplaceIP(before, pr.Old, pr.New); n > 0 {
				return "ip"
			}
		}
		return "domain"
	}

	// Files.
	fsv, err := host.NewFS(o.Root)
	if err != nil {
		return nil, err
	}
	pgData := map[string]bool{}
	for _, pg := range o.Report.Databases.Postgres {
		if pg.DataPath != "" {
			pgData[pg.DataPath] = true
		}
	}
	roots := append(Roots(o.Report, o.Selected), o.ExtraDirs...)
	scanned := 0
	for _, root := range roots {
		visit := func(fi host.FileInfo) {
			if !fi.IsRegular() || fi.Size > o.MaxBytes || skipName(fi.Name) {
				return
			}
			b, err := fsv.ReadFile(fi.Path, o.MaxBytes)
			if err != nil || bytes.IndexByte(b[:min(len(b), 8192)], 0) >= 0 {
				return
			}
			scanned++
			lines := strings.Split(string(b), "\n")
			for i, ln := range lines {
				t := strings.TrimSpace(ln)
				if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "//") {
					continue
				}
				after, ok := rewrite(ln)
				if !ok {
					continue
				}
				c := Change{Kind: "file", Reason: reason(ln, after), File: fi.Path, Line: i + 1, Applicable: true}
				if looksSecret(ln) || looksSecret(after) {
					c.Applicable = false
					c.Manual = "this line holds a secret, so it is not shown or changed automatically: edit it yourself"
					c.Before, c.After = raw(redact.Text(ln)), raw(redact.Text(after))
					if redact.Text(ln) == ln {
						c.Before, c.After = raw("[line hidden]"), raw("[line hidden]")
					}
				} else {
					c.Before, c.After = raw(ln), raw(after)
				}
				p.Changes = append(p.Changes, c)
			}
		}
		st, err := fsv.Lstat(root)
		if err != nil {
			p.Notes = append(p.Notes, fmt.Sprintf("%s does not exist on this server yet (run the migration copy first)", root))
			continue
		}
		if st.IsRegular() {
			visit(st)
			continue
		}
		if !st.IsDir() {
			continue
		}
		res, err := fsv.Walk(root, host.WalkOpts{MaxDepth: o.MaxDepth, MaxEntries: o.MaxFiles, SameDevice: true}, func(fi host.FileInfo, depth int) host.Action {
			if fi.IsDir() {
				if skipDir(fi.Name) || pgData[fi.Path] {
					return host.SkipDir
				}
				return host.Continue
			}
			visit(fi)
			return host.Continue
		})
		if err != nil {
			p.Notes = append(p.Notes, fmt.Sprintf("%s: %v", root, err))
		}
		if res.Truncated {
			p.Notes = append(p.Notes, fmt.Sprintf("%s has too many entries: only the first %d were reviewed", root, o.MaxFiles))
		}
	}
	p.Notes = append(p.Notes, fmt.Sprintf("%d text file(s) reviewed under %s", scanned, strings.Join(roots, ", ")))

	// Nginx Proxy Manager, through its API (list only).
	if o.NPM != nil {
		if err := planNPM(p, o.NPM, rewrite, reason); err != nil {
			return nil, err
		}
	}

	sort.SliceStable(p.Changes, func(i, j int) bool {
		a, b := p.Changes[i], p.Changes[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.NPMKind != b.NPMKind {
			return a.NPMKind < b.NPMKind
		}
		return a.NPMID < b.NPMID
	})
	for i := range p.Changes {
		p.Changes[i].ID = fmt.Sprintf("c%03d", max(o.FirstID, 1)+i)
	}
	if _, err := redact.Sanitize(p); err != nil {
		return nil, fmt.Errorf("the plan would contain a secret and was not written: %w", err)
	}
	return p, nil
}

func skipDir(n string) bool {
	switch n {
	case ".git", "node_modules", "vendor", "__pycache__", ".cache", "logs", "log":
		return true
	}
	return false
}

func skipName(n string) bool {
	l := strings.ToLower(n)
	for _, e := range []string{".log", ".sql", ".sqlite", ".sqlite3", ".db", ".gz", ".zip", ".tar", ".tgz", ".bak", ".hopover-bak", ".png", ".jpg", ".jpeg", ".gif", ".pdf", ".so", ".jar", ".bin", ".pem", ".key", ".crt"} {
		if strings.HasSuffix(l, e) {
			return true
		}
	}
	return false
}

// looksSecret says a line must not be shown or edited automatically.
func looksSecret(line string) bool {
	t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export "))
	if i := strings.IndexAny(t, "=:"); i > 0 {
		key := strings.Trim(strings.TrimSpace(t[:i]), `"'- `)
		if redact.SensitiveKey(key) {
			return true
		}
	}
	return redact.Text(line) != line || redact.HighEntropy(line, false)
}

func planNPM(p *Plan, api NPM, rewrite func(string) (string, bool), reason func(a, b string) string) error {
	dns := map[string]bool{}
	for _, kind := range npmapi.Kinds {
		hosts, err := api.List(kind)
		if err != nil {
			return fmt.Errorf("listing Nginx Proxy Manager %ss: %w", kind, err)
		}
		for _, h := range hosts {
			id, _ := h["id"].(float64)
			name := firstName(h)
			domains := strList(h["domain_names"])
			certID, _ := h["certificate_id"].(float64)
			base := Change{Kind: "npm", NPMKind: kind, NPMID: int(id), Name: name, Applicable: true}

			if kind != "stream" && len(domains) > 0 {
				var after []string
				changed := false
				for _, d := range domains {
					nd, ok := rewrite(d)
					changed = changed || ok
					after = append(after, nd)
					dns[nd] = true
				}
				if changed {
					c := base
					c.Field, c.Reason = "domain_names", "domain"
					c.Before, c.After = raw(domains), raw(after)
					if certID != 0 {
						c.Applicable = false
						c.Manual = "this host has a certificate for the old name: issue one for the new name in Nginx Proxy Manager first, then change the domain there"
					}
					p.Changes = append(p.Changes, c)
				}
			}
			for _, f := range []string{"forward_host", "forward_domain_name", "forwarding_host"} {
				v, ok := h[f].(string)
				if !ok || v == "" {
					continue
				}
				if nv, changed := rewrite(v); changed {
					c := base
					c.Field, c.Reason = f, reason(v, nv)
					c.Before, c.After = raw(v), raw(nv)
					p.Changes = append(p.Changes, c)
				}
			}
		}
	}
	var names []string
	for d := range dns {
		names = append(names, d)
	}
	sort.Strings(names)
	for _, d := range names {
		for _, pr := range uniqueNew(p.IPs) {
			t := "A"
			if strings.Contains(pr, ":") {
				t = "AAAA"
			}
			p.DNS = append(p.DNS, DNSRecord{Name: d, Type: t, Value: pr})
		}
	}
	return nil
}

func uniqueNew(ps []Pair) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range ps {
		if !seen[p.New] {
			seen[p.New] = true
			out = append(out, p.New)
		}
	}
	sort.Strings(out)
	return out
}

func strList(v any) []string {
	var out []string
	if l, ok := v.([]any); ok {
		for _, x := range l {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func firstName(h map[string]any) string {
	if d := strList(h["domain_names"]); len(d) > 0 {
		return d[0]
	}
	if s, ok := h["forwarding_host"].(string); ok {
		return "stream → " + s
	}
	return ""
}

// Write stores the plan with mode 0600 (it holds config lines, never secrets).
func (p *Plan) Write(file string) error {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return writeFile0600(file, append(b, '\n'))
}

// LoadPlan reads a plan written by Write.
func LoadPlan(file string) (*Plan, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var p Plan
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("%s is not a Hopover review plan: %w", file, err)
	}
	if p.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("plan schema version %d is not supported", p.SchemaVersion)
	}
	return &p, nil
}
