package watch

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aljaz-h/hopover/internal/redact"
	"github.com/aljaz-h/hopover/internal/review"
	"github.com/aljaz-h/hopover/internal/web"
)

// Review connects the page to internal/review. Everything the browser can influence is an id
// from the saved plan and, for an "Edit first" change, replacement text that review.Edited
// checks. Which files are read and which addresses are looked for come only from the
// command's own flags.
type Review struct {
	PlanPath string
	// Build makes a fresh plan (read-only on the new server). nil: the page cannot build one.
	Build func(ctx context.Context) (*review.Plan, error)
	// NPM returns a logged-in Nginx Proxy Manager client, only when a change needs it.
	NPM func() (review.NPM, error)
}

type changeOut struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Reason     string `json:"reason"`
	File       string `json:"file,omitempty"`
	Line       int    `json:"line,omitempty"`
	NPMKind    string `json:"npm_kind,omitempty"`
	Name       string `json:"name,omitempty"`
	Field      string `json:"field,omitempty"`
	Before     string `json:"before"`
	After      string `json:"after"`
	Applicable bool   `json:"applicable"`
	Manual     string `json:"manual,omitempty"`
	Editable   bool   `json:"editable"`
	Applied    bool   `json:"applied"`
}

type reviewOut struct {
	Configured bool               `json:"configured"`
	CanBuild   bool               `json:"can_build"`
	PlanAt     string             `json:"plan_at,omitempty"`
	Notes      []string           `json:"notes"`
	Changes    []changeOut        `json:"changes"`
	DNS        []review.DNSRecord `json:"dns_records"`
	DNSOn      bool               `json:"dns_on"`
	HasPlan    bool               `json:"has_plan"`
	Applied    int                `json:"applied_count"`
	Blocked    string             `json:"apply_blocked,omitempty"`
	Message    string             `json:"message,omitempty"`
}

func text(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return redact.Text(s)
	}
	return redact.Text(strings.TrimSpace(string(raw)))
}

// applyBlocked explains why changes cannot be applied yet: the cutover's final copy replaces
// the config files on this server with the old server's, so anything applied before it would
// silently be lost.
func (s *Server) applyBlocked() string {
	b, err := tail(filepath.Join(s.state, "steps.tsv"), 256<<10)
	if err != nil {
		return ""
	}
	has := false
	for _, ln := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(ln, "cut-final-sync\t") {
			has = true
		}
	}
	if !has {
		return ""
	}
	if _, err := os.Lstat(filepath.Join(s.state, "done", "cut-final-sync")); err == nil {
		return ""
	}
	return "The cutover's final copy has not run yet. It replaces the config files on this server with the old server's, so changes applied now would be lost. You can look at the plan now; apply after the cutover."
}

func (s *Server) appliedPath() string { return s.rev.PlanPath + ".applied.json" }

// forgetOverwritten: call it with revMu held.
func (s *Server) forgetOverwritten() {
	review.ForgetOverwritten(s.appliedPath(), filepath.Join(s.state, "done", "cut-final-sync"))
}

func (s *Server) reviewView() reviewOut {
	out := reviewOut{Notes: []string{}, Changes: []changeOut{}, DNS: []review.DNSRecord{}}
	s.dnsMu.Lock()
	out.DNSOn = s.dnsOn
	s.dnsMu.Unlock()
	if s.rev == nil || s.rev.PlanPath == "" {
		out.Message = "Config review is not set up. Start this page with --report, --selection and the new server's address (see the README), or run `hopover review plan` in the terminal."
		return out
	}
	out.Configured = true
	out.CanBuild = s.rev.Build != nil
	p, err := review.LoadPlan(s.rev.PlanPath)
	if err != nil {
		out.Message = "There is no plan yet."
		return out
	}
	out.HasPlan = true
	out.Blocked = s.applyBlocked()
	out.PlanAt = p.CreatedAt
	for _, n := range p.Notes {
		out.Notes = append(out.Notes, redact.Text(n))
	}
	out.DNS = append(out.DNS, p.DNS...)
	applied := map[string]bool{}
	for _, id := range review.AppliedIDs(s.appliedPath()) {
		applied[id] = true
	}
	out.Applied = len(applied)
	for _, c := range p.Changes {
		co := changeOut{ID: c.ID, Kind: c.Kind, Reason: c.Reason, File: c.File, Line: c.Line, NPMKind: c.NPMKind, Name: c.Name, Field: c.Field,
			Before: text(c.Before), After: text(c.After), Applicable: c.Applicable, Manual: c.Manual, Applied: applied[c.ID]}
		var str string
		co.Editable = c.Applicable && (c.Kind == "file" || (c.Kind == "npm" && json.Unmarshal(c.After, &str) == nil))
		out.Changes = append(out.Changes, co)
	}
	return out
}

func (s *Server) reviewState(w http.ResponseWriter, r *http.Request, _ *web.Session) {
	if s.rev != nil && s.rev.PlanPath != "" && s.revMu.TryLock() {
		s.forgetOverwritten()
		s.revMu.Unlock()
	}
	web.JSON(w, http.StatusOK, s.reviewView())
}

func notConfigured(w http.ResponseWriter) {
	web.JSON(w, http.StatusConflict, map[string]string{"error": "not_configured", "message": "Config review is not set up on this page."})
}

func busy(w http.ResponseWriter) {
	web.JSON(w, http.StatusConflict, map[string]string{"error": "busy", "message": "Another review action is running. Wait for it to finish."})
}

func (s *Server) reviewBuild(w http.ResponseWriter, r *http.Request, _ *web.Session) {
	if r.Method != http.MethodPost {
		web.JSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return
	}
	if s.rev == nil || s.rev.Build == nil || s.rev.PlanPath == "" {
		notConfigured(w)
		return
	}
	if !s.revMu.TryLock() {
		busy(w)
		return
	}
	defer s.revMu.Unlock()
	s.forgetOverwritten()
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	p, err := s.rev.Build(ctx)
	if err != nil {
		web.JSON(w, http.StatusBadGateway, map[string]string{"error": "build_failed", "message": redact.Text(err.Error())})
		return
	}
	if err := p.Write(s.rev.PlanPath); err != nil {
		web.JSON(w, http.StatusInternalServerError, map[string]string{"error": "write_failed", "message": "Could not save the plan: " + redact.Text(err.Error())})
		return
	}
	web.JSON(w, http.StatusOK, s.reviewView())
}

func (s *Server) reviewApply(w http.ResponseWriter, r *http.Request, _ *web.Session) {
	if r.Method != http.MethodPost {
		web.JSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return
	}
	if s.rev == nil || s.rev.PlanPath == "" {
		notConfigured(w)
		return
	}
	if msg := s.applyBlocked(); msg != "" {
		web.JSON(w, http.StatusConflict, map[string]string{"error": "too_early", "message": msg})
		return
	}
	var in struct {
		IDs   []string          `json:"ids"`
		Edits map[string]string `json:"edits"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil || len(in.IDs) == 0 || len(in.IDs) > 1000 {
		web.JSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request", "message": "Choose at least one change."})
		return
	}
	if !s.revMu.TryLock() {
		busy(w)
		return
	}
	defer s.revMu.Unlock()
	s.forgetOverwritten()
	p, err := review.LoadPlan(s.rev.PlanPath)
	if err != nil {
		web.JSON(w, http.StatusConflict, map[string]string{"error": "no_plan", "message": "There is no plan to apply. Check the config first."})
		return
	}
	chosen := map[string]bool{}
	for _, id := range in.IDs {
		chosen[id] = true
	}
	for id := range in.Edits {
		if !chosen[id] {
			web.JSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request", "message": "An edit was sent for a change that is not selected."})
			return
		}
	}
	edited, err := p.Edited(in.Edits)
	if err != nil {
		web.JSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "bad_edit", "message": redact.Text(err.Error())})
		return
	}
	var api review.NPM
	for _, c := range edited.Changes {
		if chosen[c.ID] && c.Kind == "npm" && api == nil {
			if s.rev.NPM == nil {
				web.JSON(w, http.StatusConflict, map[string]string{"error": "no_npm", "message": "Nginx Proxy Manager changes need --npm-url and --npm-credentials-file when this page is started."})
				return
			}
			if api, err = s.rev.NPM(); err != nil || api == nil {
				msg := "could not log in"
				if err != nil {
					msg = redact.Text(err.Error())
				}
				web.JSON(w, http.StatusBadGateway, map[string]string{"error": "npm_login", "message": msg})
				return
			}
		}
	}
	res, err := review.Apply(edited, in.IDs, api, s.appliedPath())
	if err != nil {
		web.JSON(w, http.StatusInternalServerError, map[string]string{"error": "apply_failed", "message": redact.Text(err.Error())})
		return
	}
	failed := map[string]string{}
	for id, e := range res.Failed {
		failed[id] = redact.Text(e.Error())
	}
	web.JSON(w, http.StatusOK, map[string]any{"applied": nz(res.Applied), "failed": failed, "review": s.reviewView()})
}

func nz(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (s *Server) reviewUndo(w http.ResponseWriter, r *http.Request, _ *web.Session) {
	if r.Method != http.MethodPost {
		web.JSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return
	}
	if s.rev == nil || s.rev.PlanPath == "" {
		notConfigured(w)
		return
	}
	if !s.revMu.TryLock() {
		busy(w)
		return
	}
	defer s.revMu.Unlock()
	s.forgetOverwritten()
	p, err := review.LoadPlan(s.rev.PlanPath)
	if err != nil {
		web.JSON(w, http.StatusConflict, map[string]string{"error": "no_plan", "message": "There is no plan."})
		return
	}
	var api review.NPM
	if s.rev.NPM != nil {
		if a, err := s.rev.NPM(); err == nil {
			api = a
		}
	}
	done, errs := review.Undo(p.Root, api, s.appliedPath())
	var msgs []string
	for _, e := range errs {
		msgs = append(msgs, redact.Text(e.Error()))
	}
	web.JSON(w, http.StatusOK, map[string]any{"restored": nz(done), "errors": nz(msgs), "review": s.reviewView()})
}

// ---- opt-in DNS check ------------------------------------------------------------

type dnsResult struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Expected string   `json:"expected"`
	Found    []string `json:"found"`
	Match    bool     `json:"match"`
	Error    string   `json:"error,omitempty"`
}

func (s *Server) dnsState(w http.ResponseWriter, r *http.Request, _ *web.Session) {
	s.dnsMu.Lock()
	on := s.dnsOn
	s.dnsMu.Unlock()
	web.JSON(w, http.StatusOK, map[string]any{"on": on})
}

func (s *Server) dnsToggle(w http.ResponseWriter, r *http.Request, _ *web.Session) {
	if r.Method != http.MethodPost {
		web.JSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return
	}
	var in struct {
		On bool `json:"on"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in); err != nil {
		web.JSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request"})
		return
	}
	s.dnsMu.Lock()
	s.dnsOn = in.On
	s.dnsMu.Unlock()
	web.JSON(w, http.StatusOK, map[string]any{"on": in.On})
}

// dnsCheck looks up only the names in the saved plan's DNS list, only after the person turned
// the check on, and only reads. The names never come from the browser.
func (s *Server) dnsCheck(w http.ResponseWriter, r *http.Request, _ *web.Session) {
	if r.Method != http.MethodPost {
		web.JSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
		return
	}
	s.dnsMu.Lock()
	on := s.dnsOn
	s.dnsMu.Unlock()
	if !on {
		web.JSON(w, http.StatusForbidden, map[string]string{"error": "dns_off", "message": "The DNS check is off. Turn it on first; it is the only part of Hopover that looks up names on the internet."})
		return
	}
	if s.rev == nil || s.rev.PlanPath == "" {
		notConfigured(w)
		return
	}
	p, err := review.LoadPlan(s.rev.PlanPath)
	if err != nil {
		web.JSON(w, http.StatusConflict, map[string]string{"error": "no_plan", "message": "There is no plan, so there are no DNS records to check."})
		return
	}
	look := s.look
	if look == nil {
		look = func(ctx context.Context, network, host string) ([]string, error) {
			ips, err := net.DefaultResolver.LookupIP(ctx, network, host)
			var out []string
			for _, ip := range ips {
				out = append(out, ip.String())
			}
			return out, err
		}
	}
	out := []dnsResult{}
	for i, d := range p.DNS {
		if i >= 40 {
			break
		}
		network := "ip4"
		if strings.EqualFold(d.Type, "AAAA") {
			network = "ip6"
		} else if !strings.EqualFold(d.Type, "A") {
			continue
		}
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		found, err := look(ctx, network, strings.TrimSuffix(d.Name, "."))
		cancel()
		res := dnsResult{Name: d.Name, Type: strings.ToUpper(d.Type), Expected: d.Value, Found: nz(found)}
		want := review.NormIP(d.Value)
		for _, f := range found {
			if review.NormIP(f) == want {
				res.Match = true
			}
		}
		if err != nil {
			res.Error = "no answer"
		}
		out = append(out, res)
	}
	web.JSON(w, http.StatusOK, map[string]any{"results": out, "checked_at": time.Now().UTC().Format(time.RFC3339)})
}
