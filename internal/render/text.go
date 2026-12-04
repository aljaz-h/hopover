// Package render prints the human-readable scan summary.
package render

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/aljaz-h/hopover/internal/report"
)

func Size(n int64) string {
	const u = 1024
	if n < u {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(u), 0
	for m := n / u; m >= u; m /= u {
		div *= u
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func sz(n int64, known bool) string {
	if !known {
		return "?"
	}
	return Size(n)
}

func projectSize(p report.ComposeProject) (int64, bool) {
	var total int64
	known, any := true, false
	seen := map[string]bool{}
	for _, s := range p.Services {
		for _, m := range s.Mounts {
			if m.Type == "tmpfs" || m.Source == "" || seen[m.Source] || !m.Exists || m.Note != "" && !m.SizeKnown {
				continue
			}
			seen[m.Source] = true
			any = true
			total += m.SizeBytes
			known = known && m.SizeKnown
		}
	}
	return total, known && any
}

// Text writes the summary. limitAttention caps the number of attention
// lines (0 = unlimited); the JSON report always has all of them.
func Text(w io.Writer, r *report.Report, limitAttention int) {
	h := r.Host
	fmt.Fprintf(w, "Hopover scan: %s (%s, %s)\n", orQ(h.Hostname), orQ(h.OS.Pretty), h.Arch)
	mode := "live system"
	if !r.Scan.Live {
		mode = "copy of a system at " + r.Scan.Root + " (no commands were run)"
	}
	fmt.Fprintf(w, "Generated %s · %s · tool %s\n", r.GeneratedAt, mode, r.ToolVersion)
	if len(r.Scan.Partial) > 0 {
		fmt.Fprintf(w, "WARNING: PARTIAL SCAN, %d section(s) incomplete (see the end of this summary)\n", len(r.Scan.Partial))
	}
	fmt.Fprintln(w)

	section(w, "Network")
	if len(h.Addresses) == 0 {
		fmt.Fprintln(w, "  addresses: unknown")
	}
	for _, a := range h.Addresses {
		fmt.Fprintf(w, "  %s  %s/%d  (%s, %s)\n", a.Family, a.Address, a.Prefix, a.Kind, a.Interface)
	}
	public := 0
	for _, p := range h.Ports {
		if !p.Local {
			public++
		}
	}
	fmt.Fprintf(w, "  listening ports: %d (%d reachable from outside the host)\n", len(h.Ports), public)
	for _, d := range h.Disks {
		fmt.Fprintf(w, "  disk %s: %s used of %s, %s free\n", d.MountPoint, Size(d.UsedBytes), Size(d.TotalBytes), Size(d.FreeBytes))
	}
	if h.Docker.Available {
		fmt.Fprintf(w, "  docker %s, compose %s\n", orQ(h.Docker.Version), orQ(h.Docker.ComposeVersion))
	} else {
		fmt.Fprintln(w, "  docker: not available")
	}

	section(w, fmt.Sprintf("Compose projects (%d)", len(r.ComposeProjects)))
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	for _, p := range r.ComposeProjects {
		n, ok := projectSize(p)
		fmt.Fprintf(tw, "  %s\t%s\t%d services\t%s\t%s\t%s\n", p.Name, p.State, len(p.Services), sz(n, ok), p.ManagedBy, p.WorkingDir)
	}
	tw.Flush()
	for _, p := range r.ComposeProjects {
		for _, s := range p.Services {
			if s.Image.Source == "local-build" {
				fmt.Fprintf(w, "  ! %s/%s: locally built image (uncommitted changes cannot be ruled out)\n", p.Name, s.Name)
			}
		}
		for _, n := range p.Notes {
			fmt.Fprintf(w, "  ! %s: %s\n", p.Name, n)
		}
	}

	section(w, fmt.Sprintf("Containers needing manual attention (%d)", len(r.UnmanagedContainers)))
	for _, u := range r.UnmanagedContainers {
		fmt.Fprintf(w, "  %s  [%s, %s]  image %s\n", u.Name, u.Origin, u.State, u.Image.Ref)
	}

	orphans, orphanBytes := 0, int64(0)
	for _, v := range r.Volumes {
		if v.Status == "orphaned" {
			orphans++
			orphanBytes += v.SizeBytes
		}
	}
	section(w, "Volumes and networks")
	fmt.Fprintf(w, "  %d volumes, %d orphaned (%s)\n", len(r.Volumes), orphans, Size(orphanBytes))
	ext := 0
	for _, n := range r.Networks {
		if n.External {
			ext++
		}
	}
	fmt.Fprintf(w, "  %d user networks, %d not created by a compose project\n", len(r.Networks), ext)

	section(w, "Databases and Nginx Proxy Manager")
	for _, p := range r.Databases.Postgres {
		fmt.Fprintf(w, "  PostgreSQL %s  %s  %s  data %s  (%s)\n", orQ(p.Version), p.Location, p.ID, sz(p.SizeBytes, p.SizeKnown), p.Migration)
	}
	for _, s := range r.Databases.SQLite {
		extra := ""
		if len(s.Related) > 0 {
			extra = fmt.Sprintf(" +%d wal/shm/journal", len(s.Related))
		}
		fmt.Fprintf(w, "  SQLite  %s  %s%s  (%s)\n", s.Path, Size(s.SizeBytes), extra, s.Migration)
	}
	for _, n := range r.NginxProxyManager {
		fmt.Fprintf(w, "  Nginx Proxy Manager %s  db %s  %d proxy host files, %d certificates  data %s\n", orQ(n.Version), n.DBType, n.ProxyHostFiles, n.Certificates, sz(n.DataSize+n.LESize, n.SizesKnown))
	}
	if len(r.Databases.Postgres)+len(r.Databases.SQLite)+len(r.NginxProxyManager) == 0 {
		fmt.Fprintln(w, "  none found")
	}

	cron, timers := 0, 0
	for _, j := range r.Jobs {
		if j.Kind == "cron" {
			cron++
		} else {
			timers++
		}
	}
	section(w, fmt.Sprintf("Scheduled jobs (%d cron, %d systemd timers; %d stock jobs ignored)", cron, timers, r.Scan.StockJobsSkip))
	for _, j := range r.Jobs {
		fmt.Fprintf(w, "  %s  %s  (%s)\n", j.Schedule, trunc(j.Command, 70), j.Source)
	}

	section(w, fmt.Sprintf("Backups detected (%d)", len(r.Backups)))
	low := 0
	for _, b := range r.Backups {
		if b.Confidence == "low" {
			low++
			continue
		}
		fmt.Fprintf(w, "  [%-6s] %s  %s\n", b.Confidence, b.Kind, b.Name)
		for _, why := range b.Reasons {
			fmt.Fprintf(w, "             - %s\n", why)
		}
	}
	if low > 0 {
		fmt.Fprintf(w, "  + %d low-confidence finding(s), listed with reasons in the JSON report\n", low)
	}

	section(w, fmt.Sprintf("Needs attention (%d)", len(r.Attention)))
	shown := 0
	for _, a := range r.Attention {
		if limitAttention > 0 && shown >= limitAttention {
			fmt.Fprintf(w, "  … %d more in the JSON report\n", len(r.Attention)-shown)
			break
		}
		mark := "i"
		if a.Severity == "warn" {
			mark = "!"
		}
		fmt.Fprintf(w, "  %s [%s] %s: %s\n", mark, a.Area, a.Item, a.Message)
		shown++
	}

	if len(r.Scan.Partial) > 0 {
		section(w, "Incomplete sections")
		for _, p := range r.Scan.Partial {
			fmt.Fprintf(w, "  %s: %s\n", p.Section, p.Reason)
		}
	}
}

func section(w io.Writer, t string) { fmt.Fprintf(w, "\n%s\n%s\n", t, strings.Repeat("-", len(t))) }

func orQ(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
