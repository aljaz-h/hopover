package ui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aljaz-h/hopover/internal/selection"
)

func newSrv(t *testing.T) (*Server, string) {
	t.Helper()
	r, err := selection.LoadReport("../../testdata/golden/report.json")
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "sel.json")
	s, err := New(selection.Build(r), out)
	if err != nil {
		t.Fatal(err)
	}
	return s, out
}

func do(s *Server, method, path, host, origin, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = host
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if token != "" {
		req.Header.Set("X-Hopover-Token", token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	return w
}

func TestListenLoopbackOnly(t *testing.T) {
	for _, a := range []string{":0", "0.0.0.0:0", "[::]:0", "192.0.2.1:0", "example.com:0", "8484"} {
		if ln, err := Listen(a); err == nil {
			ln.Close()
			t.Errorf("Listen(%q) succeeded", a)
		}
	}
	for _, a := range []string{"127.0.0.1:0", "localhost:0"} {
		ln, err := Listen(a)
		if err != nil {
			t.Errorf("Listen(%q): %v", a, err)
			continue
		}
		ln.Close()
	}
}

func TestHostAndOriginChecks(t *testing.T) {
	s, _ := newSrv(t)
	if w := do(s, "GET", "/api/state", "127.0.0.1:8484", "", "", ""); w.Code != 200 {
		t.Errorf("local host: %d", w.Code)
	}
	if w := do(s, "GET", "/api/state", "evil.example:8484", "", "", ""); w.Code != 403 {
		t.Errorf("rebinding host: %d", w.Code)
	}
	if w := do(s, "POST", "/api/save", "127.0.0.1:8484", "http://evil.example", s.Token(), `{"selected":[]}`); w.Code != 403 {
		t.Errorf("foreign origin: %d", w.Code)
	}
}

func TestPostNeedsToken(t *testing.T) {
	s, out := newSrv(t)
	body := `{"selected":["project:whoami"]}`
	if w := do(s, "POST", "/api/save", "127.0.0.1:1", "", "", body); w.Code != 403 {
		t.Errorf("no token: %d", w.Code)
	}
	if w := do(s, "POST", "/api/save", "127.0.0.1:1", "", "wrong", body); w.Code != 403 {
		t.Errorf("wrong token: %d", w.Code)
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("file written without a valid token")
	}
	if w := do(s, "GET", "/api/save", "127.0.0.1:1", "", s.Token(), ""); w.Code != 405 {
		t.Errorf("GET save: %d", w.Code)
	}
}

func TestSaveFlow(t *testing.T) {
	s, out := newSrv(t)
	w := do(s, "POST", "/api/save", "127.0.0.1:1", "", s.Token(), `{"selected":["project:app1"]}`)
	if w.Code != http.StatusUnprocessableEntity {
		t.Errorf("project without its database must be refused, got %d", w.Code)
	}
	w = do(s, "POST", "/api/save", "127.0.0.1:1", "", s.Token(), `{"selected":["project:whoami"]}`)
	if w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	f, err := selection.LoadSelection(out)
	if err != nil || len(f.Selected) != 1 || !s.Saved() {
		t.Fatalf("%v %+v", err, f)
	}
}

func TestStateAndPage(t *testing.T) {
	s, _ := newSrv(t)
	w := do(s, "GET", "/api/state", "localhost:1", "", "", "")
	var st stateResp
	if err := json.NewDecoder(bytes.NewReader(w.Body.Bytes())).Decode(&st); err != nil || len(st.Items) == 0 {
		t.Fatalf("%v", err)
	}
	p := do(s, "GET", "/", "localhost:1", "", "", "")
	if !strings.Contains(p.Body.String(), s.Token()) || strings.Contains(p.Body.String(), "{{TOKEN}}") {
		t.Error("token not injected")
	}
	if p.Header().Get("Content-Security-Policy") == "" {
		t.Error("no CSP")
	}
	if strings.Contains(p.Body.String(), "innerHTML") {
		t.Error("page must not use innerHTML: report data is untrusted")
	}
	if do(s, "GET", "/nope", "localhost:1", "", "", "").Code != 404 {
		t.Error("unknown path should 404")
	}
}
