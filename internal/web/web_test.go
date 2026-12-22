package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTokenIsOneTimeAndExpires(t *testing.T) {
	a := NewAuth()
	now := time.Now()
	a.Now = func() time.Time { return now }
	tok := a.NewLink()
	if _, ok := a.Redeem("wrong"); ok {
		t.Fatal("wrong token accepted")
	}
	if _, ok := a.Redeem(tok); !ok {
		t.Fatal("good token refused")
	}
	if _, ok := a.Redeem(tok); ok {
		t.Fatal("token worked twice")
	}
	t2 := a.NewLink()
	now = now.Add(11 * time.Minute)
	if _, ok := a.Redeem(t2); ok {
		t.Fatal("unused token still worked after its time")
	}
}

func TestNewLinkRevokesUnusedOnes(t *testing.T) {
	a := NewAuth()
	old := a.NewLink()
	fresh := a.NewLink()
	if _, ok := a.Redeem(old); ok {
		t.Fatal("older unused link survived a new one")
	}
	if _, ok := a.Redeem(fresh); !ok {
		t.Fatal("new link refused")
	}
}

func sessionReq(a *Auth, cookie string, method string) *http.Request {
	r := httptest.NewRequest(method, "/api/x", strings.NewReader("{}"))
	r.AddCookie(&http.Cookie{Name: cookieName(r), Value: cookie})
	return r
}

func TestSessionExpiryAndCSRF(t *testing.T) {
	a := NewAuth()
	now := time.Now()
	a.Now = func() time.Time { return now }
	c, _ := a.Redeem(a.NewLink())
	called := 0
	h := a.RequireSession(func(w http.ResponseWriter, r *http.Request, s *Session) { called++ })

	// GET ok
	w := httptest.NewRecorder()
	h.ServeHTTP(w, sessionReq(a, c, "GET"))
	if w.Code != 200 || called != 1 {
		t.Fatalf("GET: %d", w.Code)
	}
	// POST without CSRF refused
	w = httptest.NewRecorder()
	h.ServeHTTP(w, sessionReq(a, c, "POST"))
	if w.Code != 403 || called != 1 {
		t.Fatalf("POST without csrf: %d", w.Code)
	}
	// POST with CSRF ok
	s, _ := a.Lookup(sessionReq(a, c, "GET"))
	r := sessionReq(a, c, "POST")
	r.Header.Set("X-CSRF-Token", s.CSRF)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || called != 2 {
		t.Fatalf("POST with csrf: %d", w.Code)
	}
	// Another session's CSRF token does not work.
	c2, _ := a.Redeem(a.NewLink())
	s2, _ := a.Lookup(sessionReq(a, c2, "GET"))
	r = sessionReq(a, c, "POST")
	r.Header.Set("X-CSRF-Token", s2.CSRF)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("foreign csrf accepted: %d", w.Code)
	}
	// Idle expiry
	now = now.Add(31 * time.Minute)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, sessionReq(a, c, "GET"))
	if w.Code != 401 || !strings.Contains(w.Body.String(), "session_expired") {
		t.Fatalf("idle session still valid: %d %s", w.Code, w.Body)
	}
	// No cookie at all
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/x", nil))
	if w.Code != 401 || !strings.Contains(w.Body.String(), "no_session") {
		t.Fatalf("no cookie: %d %s", w.Code, w.Body)
	}
}

func TestAbsoluteExpiry(t *testing.T) {
	a := NewAuth()
	now := time.Now()
	a.Now = func() time.Time { return now }
	c, _ := a.Redeem(a.NewLink())
	for i := 0; i < 20; i++ { // stays active, but not forever
		now = now.Add(25 * time.Minute)
		if s, _ := a.Lookup(sessionReq(a, c, "GET")); s == nil {
			if i < 18 {
				t.Fatalf("expired too early at step %d", i)
			}
			return
		}
	}
	t.Fatal("active session never hit the absolute limit")
}

func TestSecureHeadersAndHostChecks(t *testing.T) {
	h := Secure(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	do := func(host, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = host
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := do("127.0.0.1:8484", "")
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	for k, want := range map[string]string{"Referrer-Policy": "no-referrer", "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff"} {
		if w.Header().Get(k) != want {
			t.Errorf("%s = %q", k, w.Header().Get(k))
		}
	}
	csp := w.Header().Get("Content-Security-Policy")
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") || !strings.Contains(csp, "default-src 'none'") {
		t.Errorf("weak CSP: %s", csp)
	}
	if do("evil.example:8484", "").Code != 403 {
		t.Error("foreign Host accepted (DNS rebinding)")
	}
	if do("127.0.0.1:8484", "http://evil.example").Code != 403 {
		t.Error("foreign Origin accepted")
	}
	if do("127.0.0.1:8484", "http://127.0.0.1:9999").Code != 403 {
		t.Error("Origin on another port accepted")
	}
	if do("127.0.0.1:8484", "http://127.0.0.1:8484").Code != 200 {
		t.Error("same-origin refused")
	}
}

func TestListenRefusesNonLoopback(t *testing.T) {
	for _, a := range []string{"0.0.0.0:0", ":0", "192.0.2.1:0", "example.com:80"} {
		if ln, err := Listen(a); err == nil {
			ln.Close()
			t.Errorf("Listen(%q) succeeded", a)
		}
	}
	ln, err := Listen("localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
}

func TestAssetsEmbeddedAndNoExternalReferences(t *testing.T) {
	srv := httptest.NewServer(Secure(Assets()))
	defer srv.Close()
	get := func(p string) (int, string, string) {
		resp, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var sb strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(buf)
			sb.Write(buf[:n])
			if err != nil {
				break
			}
		}
		return resp.StatusCode, resp.Header.Get("Content-Type"), sb.String()
	}
	for _, f := range []string{"/assets/fonts/Poppins-Regular.ttf", "/assets/fonts/Poppins-Medium.ttf", "/assets/fonts/Poppins-SemiBold.ttf", "/assets/fonts/Poppins-Light.ttf", "/assets/fonts/JetBrainsMono-Regular.ttf", "/assets/fonts/JetBrainsMono-Medium.ttf"} {
		if code, ct, body := get(f); code != 200 || ct != "font/ttf" || len(body) < 50000 {
			t.Errorf("%s: %d %s %d bytes", f, code, ct, len(body))
		}
	}
	for _, f := range []string{"/assets/app.css", "/assets/app.js"} {
		code, _, body := get(f)
		if code != 200 {
			t.Fatalf("%s: %d", f, code)
		}
		for _, bad := range []string{"http://", "https://", "//cdn", "@import", "eval(", "innerHTML", "document.write", "insertAdjacentHTML", "setAttribute('style'"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s contains %q", f, bad)
			}
		}
	}
	for f, want := range map[string]string{"/assets/favicon.svg": "image/svg+xml", "/assets/favicon-32.png": "image/png", "/assets/apple-touch-icon.png": "image/png"} {
		if code, ct, body := get(f); code != 200 || ct != want || len(body) < 200 {
			t.Errorf("%s: %d %s", f, code, ct)
		}
	}
	if code, _, _ := get("/assets/../index.go"); code == 200 {
		t.Error("path escape served")
	}
	if code, _, _ := get("/assets/fonts/"); code == 200 {
		t.Error("directory listing served")
	}
	for _, sh := range []string{string(Shell()), string(RunShell())} {
		for _, bad := range []string{"http://", "https://", "<style", " style=", "onclick=", "<script>"} {
			if strings.Contains(sh, bad) {
				t.Errorf("shell contains %q (needs CSP-safe, local-only markup)", bad)
			}
		}
	}
	for _, f := range []string{"run.js", "app.js"} {
		b, _ := assets.ReadFile("assets/" + f)
		for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function", "http://", "https://", "setAttribute('style'", ".style.cssText"} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s contains %q", f, bad)
			}
		}
	}
}
