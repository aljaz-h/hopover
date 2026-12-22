package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Both pages are opened on 127.0.0.1 through tunnels, and browsers send a cookie to every port.
func TestTwoPagesDoNotSignEachOtherOut(t *testing.T) {
	jar := map[string]*http.Cookie{} // like a browser: by name, ports ignored
	req := func(host string) *http.Request {
		r := httptest.NewRequest("GET", "http://"+host+"/", nil)
		for _, c := range jar {
			r.AddCookie(c)
		}
		return r
	}
	open := func(a *Auth, host string) {
		c, _ := a.Redeem(a.NewLink())
		w := httptest.NewRecorder()
		a.SetCookie(w, req(host), c)
		for _, ck := range w.Result().Cookies() {
			jar[ck.Name] = ck
		}
	}
	old, nw := NewAuth(), NewAuth()
	open(old, "127.0.0.1:8484")
	open(nw, "127.0.0.1:8585")
	if s, _ := old.Lookup(req("127.0.0.1:8484")); s == nil {
		t.Error("opening the new server's page signed the old server's page out")
	}
	if s, _ := nw.Lookup(req("127.0.0.1:8585")); s == nil {
		t.Error("new page not signed in")
	}
}
