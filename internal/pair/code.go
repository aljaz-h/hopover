// Package pair links the old and the new server for one migration.
//
// The new server opens one TLS port while a one-time code is live. The old server pastes the
// code. The code carries a secret and the hash of the new server's throw-away certificate, so
// the old server knows who it is talking to before it sends anything, and the new server knows
// the other end holds the secret, bound to this very TLS session so a recorded proof is useless.
//
// What crosses the link is small and fixed: the scan report (no secret values) from old to new,
// and read-only status (container states) from old to new. The old server never runs anything
// the new one sends: the client ignores everything except acknowledgements and pings.
package pair

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"errors"
	"strings"
)

const (
	secretLen = 16
	pinLen    = 16
	sumLen    = 2
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// ErrCode is returned for a code that is not a Hopover code or has a typo.
var ErrCode = errors.New("this is not a valid Hopover code (check for a typo or a missing part)")

func codeSum(secret, pin []byte) []byte {
	h := sha256.New()
	h.Write([]byte("hopover-code-v1\x00"))
	h.Write(secret)
	h.Write(pin)
	return h.Sum(nil)[:sumLen]
}

// EncodeCode returns the text the person copies: HOP1 followed by groups of five letters.
func EncodeCode(secret, pin []byte) string {
	raw := append(append(append([]byte{}, secret...), pin...), codeSum(secret, pin)...)
	s := b32.EncodeToString(raw)
	var parts []string
	for len(s) > 0 {
		n := min(5, len(s))
		parts = append(parts, s[:n])
		s = s[n:]
	}
	return "HOP1-" + strings.Join(parts, "-")
}

// ParseCode accepts the code with or without dashes, spaces and line breaks, in any case.
func ParseCode(code string) (secret, pin []byte, err error) {
	s := strings.ToUpper(code)
	s = strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' || r == '\n' || r == '\r' || r == '\t' {
			return -1
		}
		return r
	}, s)
	s = strings.TrimPrefix(s, "HOP1")
	raw, e := b32.DecodeString(s)
	if e != nil || len(raw) != secretLen+pinLen+sumLen {
		return nil, nil, ErrCode
	}
	secret, pin = raw[:secretLen], raw[secretLen:secretLen+pinLen]
	if subtle.ConstantTimeCompare(raw[secretLen+pinLen:], codeSum(secret, pin)) != 1 {
		return nil, nil, ErrCode
	}
	return secret, pin, nil
}
