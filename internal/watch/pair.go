package watch

import (
	"net"
	"net/http"

	"github.com/aljaz-h/hopover/internal/web"
)

// pairStart opens the pairing port and returns the one-time code, once. The code is not part of
// any later answer.
func (s *Server) pairStart(w http.ResponseWriter, r *http.Request, _ *web.Session) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.pair == nil {
		web.JSON(w, http.StatusConflict, map[string]string{"error": "off", "message": "Pairing is not turned on: start this page with --pair."})
		return
	}
	o, err := s.pair.Start()
	if err != nil {
		web.JSON(w, http.StatusInternalServerError, map[string]string{"error": "listen", "message": "Cannot open the pairing port: " + err.Error()})
		return
	}
	to := net.JoinHostPort("<this-server-ip>", o.Port)
	if s.pairHost != "" {
		to = net.JoinHostPort(s.pairHost, o.Port)
	}
	web.JSON(w, http.StatusOK, map[string]any{"code": o.Code, "port": o.Port, "expires": o.Expires, "fingerprint": o.Fingerprint, "join_to": to})
}

func (s *Server) pairStop(w http.ResponseWriter, r *http.Request, _ *web.Session) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.pair != nil {
		s.pair.Stop()
	}
	web.JSON(w, http.StatusOK, map[string]bool{"ok": true})
}
