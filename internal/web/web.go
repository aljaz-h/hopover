package web

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
)

//go:embed assets
var assets embed.FS

// CSP allows only this binary's own files. There is no inline script or
// style: dynamic sizes are set through the CSSOM, which CSP permits.
const CSP = "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// Secure rejects requests whose Host or Origin is not local (DNS rebinding,
// cross-site requests) and sets the security headers on every response.
func Secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", CSP)
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("Pragma", "no-cache")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
		if !LocalHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			u, err := url.Parse(o)
			if err != nil || u.Host != r.Host {
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// LocalHost reports whether a Host header names this machine's loopback.
func LocalHost(hostport string) bool {
	h := hostport
	if hh, _, err := net.SplitHostPort(hostport); err == nil {
		h = hh
	}
	h = strings.Trim(h, "[]")
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// Listen opens addr and refuses anything that is not a loopback address.
func Listen(addr string) (net.Listener, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("bad --addr %q: %w", addr, err)
	}
	if host == "" {
		return nil, errors.New("--addr must name a loopback address such as 127.0.0.1:8484; the UI never listens on all interfaces")
	}
	ip := net.ParseIP(host)
	if ip == nil {
		if host != "localhost" {
			return nil, fmt.Errorf("--addr host %q is not allowed: use 127.0.0.1, [::1] or localhost", host)
		}
		ip = net.IPv4(127, 0, 0, 1)
		addr = net.JoinHostPort("127.0.0.1", port)
	}
	if !ip.IsLoopback() {
		return nil, fmt.Errorf("--addr %s is not a loopback address: the UI listens on localhost only (use an SSH tunnel)", addr)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	if ta, ok := ln.Addr().(*net.TCPAddr); !ok || !ta.IP.IsLoopback() {
		ln.Close()
		return nil, errors.New("listener is not on a loopback address")
	}
	return ln, nil
}

// Assets serves the embedded fonts, styles and script under /assets/.
// They are public and contain no data.
func Assets() http.Handler {
	sub, _ := fs.Sub(assets, "assets")
	return http.StripPrefix("/assets/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := path.Clean(r.URL.Path)
		f, err := sub.Open(p)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		if st, err := f.Stat(); err != nil || st.IsDir() {
			http.NotFound(w, r)
			return
		}
		ct := mime.TypeByExtension(path.Ext(p))
		switch path.Ext(p) {
		case ".js":
			ct = "text/javascript; charset=utf-8"
		case ".css":
			ct = "text/css; charset=utf-8"
		case ".ttf":
			ct = "font/ttf"
		case ".svg":
			ct = "image/svg+xml"
		case ".png":
			ct = "image/png"
		}
		w.Header().Set("Content-Type", ct)
		io.Copy(w, f)
	}))
}

// Shell returns the HTML shell of the single-page app.
func Shell() []byte {
	b, _ := assets.ReadFile("assets/index.html")
	return b
}

// RunShell returns the HTML shell of the page on the new server (review, progress, finish).
func RunShell() []byte {
	b, _ := assets.ReadFile("assets/run.html")
	return b
}

// JSON writes v as JSON with the given status.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// Gate pages are shown when there is no valid session. They are static and
// use only the embedded stylesheet.
const (
	GateNeeded  = "needed"
	GateUsed    = "used"
	GateExpired = "expired"
)

// GatePage writes the "you need a new link" page with status 401.
func GatePage(w http.ResponseWriter, kind string) {
	title, text := "Access link needed", "This page can only be opened with a one-time link printed in the terminal where Hopover is running."
	switch kind {
	case GateUsed:
		title, text = "This link no longer works", "Access links work once, and only for a few minutes. This one was already used or has expired."
	case GateExpired:
		title, text = "Your session ended", "For safety the page signs out after a period of inactivity."
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusUnauthorized)
	fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Hopover: %s</title><link rel="icon" href="/assets/favicon.svg" type="image/svg+xml"><link rel="stylesheet" href="/assets/app.css"></head><body class="gate"><main class="gate-card" id="main"><p class="brand">Hopover</p><h1>%s</h1><p>%s</p><p>To get a new link, go to the terminal where Hopover is running (<code>hopover select</code> on the old server, <code>hopover watch</code> on the new one) and press <kbd>Enter</kbd>. It prints a fresh link; open that one.</p></main></body></html>`,
		html.EscapeString(title), html.EscapeString(title), html.EscapeString(text))
}
