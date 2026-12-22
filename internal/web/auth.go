// Package web is the shared foundation of Hopover's local web pages:
// security headers, the one-time access link, sessions, CSRF protection and
// the embedded fonts, styles and script. Nothing here loads anything from
// outside the binary.
package web

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net"
	"net/http"
	"sync"
	"time"
)

// cookieName includes the port. Browsers share cookies between all ports of 127.0.0.1, so with one
// name the page of the old server and the page of the new one would sign each other out.
func cookieName(r *http.Request) string {
	_, port, err := net.SplitHostPort(r.Host)
	if err != nil || !rePort.MatchString(port) {
		port = "80"
	}
	return "hopover_session_" + port
}

// Auth issues one-time access links and tracks sessions. A link works once
// and only until TokenTTL passes unused. A session ends after Idle without a
// request, or Absolute after it began. An open page refreshes itself, which counts as a request:
// it must not sign the user out in the middle of a long copy.
type Auth struct {
	TokenTTL time.Duration
	Idle     time.Duration
	Absolute time.Duration
	Now      func() time.Time

	mu       sync.Mutex
	tokens   map[string]time.Time // sha256(token) -> expiry
	sessions map[string]*Session  // sha256(cookie) -> session
}

// Session is one logged-in browser.
type Session struct {
	CSRF    string
	created time.Time
	last    time.Time
}

// NewAuth returns an Auth with defaults: links live 10 minutes unused,
// sessions 30 minutes idle and 8 hours overall.
func NewAuth() *Auth {
	return &Auth{TokenTTL: 10 * time.Minute, Idle: 30 * time.Minute, Absolute: 8 * time.Hour,
		Now: time.Now, tokens: map[string]time.Time{}, sessions: map[string]*Session{}}
}

func hash(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func random() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("hopover: no randomness: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// NewLink creates a fresh one-time token and revokes every earlier one that
// was never used. Existing sessions stay valid.
func (a *Auth) NewLink() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tokens = map[string]time.Time{}
	t := random()
	a.tokens[hash(t)] = a.Now().Add(a.TokenTTL)
	return t
}

// Redeem burns a token. It returns the cookie value of a new session.
func (a *Auth) Redeem(token string) (cookie string, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	k := hash(token)
	exp, found := a.tokens[k]
	delete(a.tokens, k)
	if !found || !a.Now().Before(exp) {
		return "", false
	}
	c := random()
	now := a.Now()
	a.sessions[hash(c)] = &Session{CSRF: random(), created: now, last: now}
	return c, true
}

// Lookup returns the request's session, and whether it carried a session cookie that is no
// longer valid (as opposed to carrying none).
func (a *Auth) Lookup(r *http.Request) (s *Session, hadCookie bool) {
	ck, err := r.Cookie(cookieName(r))
	if err != nil || ck.Value == "" {
		return nil, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	k := hash(ck.Value)
	s = a.sessions[k]
	if s == nil {
		return nil, true
	}
	now := a.Now()
	if now.Sub(s.last) > a.Idle || now.Sub(s.created) > a.Absolute {
		delete(a.sessions, k)
		return nil, true
	}
	s.last = now
	return s, true
}

// SetCookie starts the browser session.
func (a *Auth) SetCookie(w http.ResponseWriter, r *http.Request, cookie string) {
	http.SetCookie(w, &http.Cookie{Name: cookieName(r), Value: cookie, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: int(a.Absolute / time.Second)})
}

type ctxKey struct{}

// RequireSession wraps an API handler: no valid session gives 401 with a
// machine-readable reason. POST requests must also carry the session's CSRF
// token in X-CSRF-Token (another site cannot read it, nor send that header here).
func (a *Auth) RequireSession(next func(w http.ResponseWriter, r *http.Request, s *Session)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, had := a.Lookup(r)
		if s == nil {
			reason := "no_session"
			if had {
				reason = "session_expired"
			}
			JSON(w, http.StatusUnauthorized, map[string]string{"error": reason})
			return
		}
		if r.Method == http.MethodPost {
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(s.CSRF)) != 1 {
				JSON(w, http.StatusForbidden, map[string]string{"error": "bad_csrf"})
				return
			}
		} else if r.Method != http.MethodGet {
			JSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
			return
		}
		next(w, r, s)
	})
}
