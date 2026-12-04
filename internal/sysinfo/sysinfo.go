// Package sysinfo collects host facts: OS, addresses, listening ports, disks.
package sysinfo

import (
	"context"
	"encoding/json"
	"net/netip"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/aljaz-h/hopover/internal/collect"
	"github.com/aljaz-h/hopover/internal/report"
)

func Collect(ctx context.Context, env *collect.Env) report.HostInfo {
	h := report.HostInfo{Addresses: []report.IfaceAddr{}, Ports: []report.Listener{}, Disks: []report.Disk{}}
	if b, err := env.FS.ReadFile("/etc/hostname", 1024); err == nil {
		h.Hostname = strings.TrimSpace(string(b))
	}
	if b, err := env.FS.ReadFile("/etc/os-release", 16<<10); err == nil {
		h.OS = ParseOSRelease(b)
	} else {
		env.FileErr("host", "/etc/os-release", err)
	}
	if env.Live {
		h.Arch = runtime.GOARCH
		if b, err := env.FS.ReadFile("/proc/sys/kernel/osrelease", 256); err == nil {
			h.Kernel = strings.TrimSpace(string(b))
		}
	} else {
		h.Arch, h.Kernel = "unknown", "unknown"
		env.AddPartial("host", "architecture and kernel are not read when --root is not /")
	}
	if h.OS.ID != "ubuntu" && h.OS.ID != "debian" && h.OS.ID != "" {
		env.Warn("host", h.OS.Pretty, "Hopover targets Ubuntu and Debian; this OS is untested")
	}
	if h.Arch != "amd64" && h.Arch != "unknown" {
		env.Warn("host", h.Arch, "Hopover targets x86-64 only")
	}

	if !env.Live {
		env.AddPartial("network", "addresses, listening ports and disk usage need commands and are skipped when --root is not /")
		return h
	}
	if b, err := env.Exec(ctx, "ip", "-j", "addr", "show"); err != nil {
		env.AddPartial("network", "ip addr failed: "+err.Error())
	} else if addrs, err := ParseIPAddr(b); err != nil {
		env.AddPartial("network", "could not parse ip output")
	} else {
		h.Addresses = addrs
	}
	if b, err := env.Exec(ctx, "ss", "-H", "-ltunp"); err != nil {
		env.AddPartial("ports", "ss failed: "+err.Error())
	} else {
		h.Ports = ParseSS(b)
		if env.EUID != 0 {
			env.AddPartial("ports", "process names are only shown to root")
		}
	}
	if b, err := env.Exec(ctx, "df", "-P", "-T", "-B1", "-x", "tmpfs", "-x", "devtmpfs", "-x", "squashfs", "-x", "overlay"); err != nil {
		env.AddPartial("disks", "df failed: "+err.Error())
	} else {
		h.Disks = ParseDF(b)
	}
	return h
}

func ParseOSRelease(b []byte) report.OSInfo {
	var o report.OSInfo
	for _, l := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), "=")
		if !ok {
			continue
		}
		v = strings.Trim(v, `"'`)
		switch k {
		case "ID":
			o.ID = v
		case "VERSION_ID":
			o.Version = v
		case "VERSION_CODENAME":
			o.Codename = v
		case "PRETTY_NAME":
			o.Pretty = v
		}
	}
	return o
}

var skipIface = []string{"docker", "br-", "veth", "virbr", "cni", "flannel", "lo"}

func skippedIface(n string) bool {
	if n == "lo" {
		return true
	}
	for _, p := range skipIface[:6] {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return false
}

// ParseIPAddr parses `ip -j addr show`, keeping global addresses only.
func ParseIPAddr(b []byte) ([]report.IfaceAddr, error) {
	var raw []struct {
		Ifname   string `json:"ifname"`
		AddrInfo []struct {
			Family    string `json:"family"`
			Local     string `json:"local"`
			Prefixlen int    `json:"prefixlen"`
			Scope     string `json:"scope"`
		} `json:"addr_info"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	out := []report.IfaceAddr{}
	for _, ifc := range raw {
		if skippedIface(ifc.Ifname) {
			continue
		}
		for _, a := range ifc.AddrInfo {
			ip, err := netip.ParseAddr(a.Local)
			if err != nil || a.Scope != "global" || ip.IsLinkLocalUnicast() {
				continue
			}
			fam := "ipv4"
			if ip.Is6() {
				fam = "ipv6"
			}
			out = append(out, report.IfaceAddr{Interface: ifc.Ifname, Family: fam, Address: a.Local, Prefix: a.Prefixlen, Kind: kind(ip)})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Family != out[j].Family {
			return out[i].Family < out[j].Family
		}
		return out[i].Address < out[j].Address
	})
	return out, nil
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

func kind(ip netip.Addr) string {
	switch {
	case cgnat.Contains(ip):
		return "cgnat"
	case ip.IsPrivate():
		return "private"
	}
	return "public"
}

// ParseSS parses `ss -H -ltunp`.
func ParseSS(b []byte) []report.Listener {
	out := []report.Listener{}
	seen := map[string]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 5 {
			continue
		}
		proto := f[0]
		local := f[4]
		i := strings.LastIndex(local, ":")
		if i < 0 {
			continue
		}
		port, err := strconv.Atoi(local[i+1:])
		if err != nil {
			continue
		}
		addr := strings.Trim(local[:i], "[]")
		if j := strings.Index(addr, "%"); j >= 0 {
			addr = addr[:j]
		}
		li := report.Listener{Proto: proto, Address: addr, Port: port}
		for _, fld := range f[5:] {
			if strings.HasPrefix(fld, "users:") {
				if a := strings.Index(fld, `(("`); a >= 0 {
					rest := fld[a+3:]
					if e := strings.Index(rest, `"`); e >= 0 {
						li.Process = rest[:e]
					}
				}
			}
		}
		if ip, err := netip.ParseAddr(addr); err == nil {
			li.Local = ip.IsLoopback()
		}
		k := proto + addr + strconv.Itoa(port)
		if !seen[k] {
			seen[k] = true
			out = append(out, li)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Port != out[j].Port {
			return out[i].Port < out[j].Port
		}
		if out[i].Proto != out[j].Proto {
			return out[i].Proto < out[j].Proto
		}
		return out[i].Address < out[j].Address
	})
	return out
}

// ParseDF parses `df -P -T -B1`.
func ParseDF(b []byte) []report.Disk {
	out := []report.Disk{}
	for i, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if i == 0 || len(f) < 7 {
			continue
		}
		total, e1 := strconv.ParseInt(f[2], 10, 64)
		used, e2 := strconv.ParseInt(f[3], 10, 64)
		free, e3 := strconv.ParseInt(f[4], 10, 64)
		if e1 != nil || e2 != nil || e3 != nil {
			continue
		}
		out = append(out, report.Disk{Filesystem: f[0], Type: f[1], TotalBytes: total, UsedBytes: used, FreeBytes: free, MountPoint: strings.Join(f[6:], " ")})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MountPoint < out[j].MountPoint })
	return out
}
