// Package redact keeps secrets out of everything Hopover prints or writes.
//
// There are three layers:
//
//  1. Text and KV scrub free text (commands, labels, healthchecks, command
//     errors, log lines) at the point where it is collected.
//  2. Sanitize walks the finished report. A known secret pattern that is
//     still there is a bug, so it fails the scan. A high-entropy value is
//     replaced and reported as a warning.
//  3. Collectors only ever record environment variable *names*, never values.
package redact

import (
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strings"
)

const Mask = "***"
const Redacted = "[REDACTED]"

// ---- layer 1: scrubbing free text ------------------------------------------

type known struct {
	Name string
	RE   *regexp.Regexp
}

// KnownPatterns are secret formats specific enough to be certain about.
var KnownPatterns = []known{
	{"private-key-block", regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`)},
	{"aws-access-key-id", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"github-token", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{40,})\b`)},
	{"gitlab-token", regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}\b`)},
	{"slack-token", regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}\b`)},
	{"stripe-key", regexp.MustCompile(`\b[sr]k_(?:live|test)_[A-Za-z0-9]{16,}\b`)},
	{"google-api-key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)},
	{"docker-pat", regexp.MustCompile(`\bdckr_pat_[A-Za-z0-9_-]{20,}\b`)},
	{"npm-token", regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36}\b`)},
	{"sendgrid-key", regexp.MustCompile(`\bSG\.[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{16,}\b`)},
	{"anthropic-or-openai-key", regexp.MustCompile(`\bsk-(?:ant-)?[A-Za-z0-9_-]{24,}\b`)},
	{"url-credentials", regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s:/@'"*]+:[^\s@/'"*]+@`)},
	{"bearer-token", regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{16,}`)},
	{"credential-assignment", regexp.MustCompile(`(?i)(?:pass(?:word|wd|phrase)?|secret|token|api[_-]?key|access[_-]?key|private[_-]?key)[\w.-]*\s*[=:]\s*["']?[^\s*\[\]"'$\{]{8,}`)},
}

var (
	reURLCreds   = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^\s:/@'"]+):([^\s@/'"]+)@`)
	reFlagSecret = regexp.MustCompile(`(?i)(--[a-z0-9_-]*(?:pass(?:word|wd|phrase)?|secret|token|api[-_]?key|access[-_]?key|auth|credentials?)[a-z0-9_-]*|-(?:pass(?:word|wd|phrase)?|secret|token|api[-_]?key|access[-_]?key|auth|credentials?)[a-z0-9_-]*)(=|\s+)("[^"]*"|'[^']*'|[^\s-]\S*)`)
	reEnvSecret  = regexp.MustCompile(`(?i)\b([A-Z0-9_.-]*(?:PASS(?:WORD|WD|PHRASE)?|SECRET|TOKEN|API_?KEY|ACCESS_?KEY|PRIVATE_?KEY|CREDENTIAL|AUTH|PSK)[A-Z0-9_.-]*)=("[^"]*"|'[^']*'|\S+)`)
	reAuthHeader = regexp.MustCompile(`(?i)(authorization:\s*(?:bearer|basic|token)?\s*)[^\s'"]+`)
	reCurlUser   = regexp.MustCompile(`(?i)(\s-u\s+|--user[=\s]+)([^\s:]+):(\S+)`)
	reSshpass    = regexp.MustCompile(`(?i)(sshpass\s+-p\s*)(\S+)`)
	reMysqlP     = regexp.MustCompile(`(\s-p)([^\s'"=-]\S*)`)
)

// Text scrubs secrets out of free text. It is idempotent.
func Text(s string) string {
	if s == "" {
		return s
	}
	s = reURLCreds.ReplaceAllString(s, "$1:"+Mask+"@")
	s = reCurlUser.ReplaceAllString(s, "$1$2:"+Mask)
	s = reSshpass.ReplaceAllString(s, "$1"+Mask)
	s = reAuthHeader.ReplaceAllString(s, "$1"+Mask)
	s = reFlagSecret.ReplaceAllString(s, "$1$2"+Mask)
	s = reEnvSecret.ReplaceAllString(s, "$1="+Mask)
	if l := strings.ToLower(s); strings.Contains(l, "mysql") || strings.Contains(l, "mariadb") {
		s = reMysqlP.ReplaceAllString(s, "$1"+Mask)
	}
	for _, k := range KnownPatterns {
		if k.Name == "credential-assignment" || k.Name == "url-credentials" {
			continue // handled above; their leftovers fail Sanitize
		}
		s = k.RE.ReplaceAllString(s, Redacted)
	}
	return s
}

// sensitiveSubstr are fragments that mark a name as secret wherever they
// appear (CLIENTSECRET, DB_PASSWORD, accesskey...).
var sensitiveSubstr = []string{
	"password", "passwd", "passphrase", "secret", "apikey", "api_key", "api-key", "api.key",
	"accesskey", "access_key", "access-key", "access.key", "privatekey", "private_key", "private-key", "private.key",
	"credential", "htpasswd", "basicauth", "jwt", "bearer", "cookie", "signature", "connectionstring",
}

// sensitiveToken are whole words (split on . _ - /) that mark a name as secret.
var sensitiveToken = map[string]bool{
	"pass": true, "pwd": true, "auth": true, "authorization": true, "token": true, "tokens": true,
	"psk": true, "dsn": true, "salt": true,
}

// SensitiveKey reports whether a variable, flag or label name suggests that
// its value is a secret. Words are matched as words, so PASSED_ON and
// org.opencontainers.image.authors are not secrets but DB_PASSWORD and
// GITHUB_TOKEN are.
func SensitiveKey(k string) bool {
	l := strings.ToLower(k)
	for _, s := range sensitiveSubstr {
		if strings.Contains(l, s) {
			return true
		}
	}
	toks := strings.FieldsFunc(l, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') })
	for _, t := range toks {
		if sensitiveToken[t] || len(t) > 5 && (strings.HasSuffix(t, "token") || strings.HasSuffix(t, "secret") || strings.HasSuffix(t, "password")) {
			return true
		}
		if t == "key" && strings.Contains(l, "ssh") {
			return true
		}
	}
	return false
}

// KV scrubs a name/value pair such as a label or an environment entry.
func KV(key, val string) string {
	if SensitiveKey(key) {
		return Redacted
	}
	return Text(val)
}

// ---- layer 2: final pass over the report -----------------------------------

// Hit is a value Sanitize replaced.
type Hit struct {
	Path   string // JSON path, never the value
	Reason string
}

// SecretError means a known secret pattern survived into the report.
type SecretError struct{ Findings []Hit }

func (e *SecretError) Error() string {
	var b strings.Builder
	b.WriteString("refusing to write the report: known secret patterns found (this is a bug in Hopover; nothing was written):")
	for _, f := range e.Findings {
		fmt.Fprintf(&b, "\n  %s: %s", f.Path, f.Reason)
	}
	return b.String()
}

// FindKnown returns the name of the first known secret pattern in s.
func FindKnown(s string) (string, bool) {
	for _, k := range KnownPatterns {
		if k.RE.MatchString(s) {
			return k.Name, true
		}
	}
	return "", false
}

var (
	reDigest = regexp.MustCompile(`(?i)\b(?:sha1|sha256|sha512|md5):[0-9a-f]{16,}`)
	reUUID   = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	reToken  = regexp.MustCompile(`[A-Za-z0-9+_.-]{20,}`)
	reHex    = regexp.MustCompile(`^[0-9a-fA-F]+$`)
)

// Entropy is the Shannon entropy of s in bits per character.
func Entropy(s string) float64 {
	if s == "" {
		return 0
	}
	var freq [256]int
	for i := 0; i < len(s); i++ {
		freq[s[i]]++
	}
	var h float64
	n := float64(len(s))
	for _, c := range freq {
		if c > 0 {
			p := float64(c) / n
			h -= p * math.Log2(p)
		}
	}
	return h
}

func classes(s string) int {
	var lo, up, di bool
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
			lo = true
		case r >= 'A' && r <= 'Z':
			up = true
		case r >= '0' && r <= '9':
			di = true
		}
	}
	n := 0
	for _, b := range []bool{lo, up, di} {
		if b {
			n++
		}
	}
	return n
}

// HighEntropy reports whether s contains a token that looks like a random
// secret. Image digests and UUIDs are ignored. hexOK exempts long hex runs
// (anonymous volume names inside docker paths).
func HighEntropy(s string, hexOK bool) bool {
	s = reDigest.ReplaceAllString(s, " ")
	s = reUUID.ReplaceAllString(s, " ")
	for _, tok := range reToken.FindAllString(s, -1) {
		tok = strings.Trim(tok, ".-_")
		n := len(tok)
		if n < 20 {
			continue
		}
		if reHex.MatchString(tok) {
			if !hexOK && n >= 32 && Entropy(tok) >= 3.0 {
				return true
			}
			continue
		}
		e := Entropy(tok)
		if classes(tok) < 2 {
			continue
		}
		// Words joined by - _ . (file names, version strings) have lower
		// entropy than random tokens, but long ones come close to the plain
		// thresholds, so they need a clearly random-looking value.
		min := 3.8
		if n >= 32 {
			min = 4.0
		}
		if strings.ContainsAny(tok, "-_.") {
			min = 4.3
			// A name made only of short words (file names such as
			// bundled-python3-unix-linux-x86_64.manifest) is not a secret.
			longest := 0
			for _, w := range strings.FieldsFunc(tok, func(r rune) bool { return r == '-' || r == '_' || r == '.' }) {
				if len(w) > longest && !allDigits(w) { // timestamps are fine
					longest = len(w)
				}
			}
			if longest < 10 {
				continue
			}
		}
		if e >= min {
			return true
		}
	}
	return false
}

// safeKeys are JSON field names whose values are identifiers or hashes by
// construction and are exempt from the entropy check. Known secret patterns
// are still checked everywhere.
var safeKeys = map[string]bool{
	"id": true, "image_id": true, "container_id": true, "digest": true, "digests": true,
	"repo_digests": true, "commit": true, "commit_hash": true, "sha256": true, "uuid": true,
	"generated_at": true, "created": true, "started_at": true, "git_commit": true, "root": true,
}

// Sanitize walks v (a pointer to the report) and enforces the rules of
// layer 2. It returns the entropy redactions it made, or a *SecretError.
func Sanitize(v any) ([]Hit, error) {
	var hits, fatal []Hit
	walk(reflect.ValueOf(v), "$", "", &hits, &fatal)
	if len(fatal) > 0 {
		return nil, &SecretError{fatal}
	}
	return hits, nil
}

func check(s, path, key string, hits, fatal *[]Hit) (string, bool) {
	if s == "" || s == Redacted {
		return s, false
	}
	if name, ok := FindKnown(s); ok {
		*fatal = append(*fatal, Hit{path, name})
		return s, false
	}
	if safeKeys[key] {
		return s, false
	}
	// Anonymous Docker volumes are named by a 64-digit hex string.
	hexOK := strings.HasPrefix(s, "/var/lib/docker/") || key == "volume" || strings.Contains(path, "volumes[")
	if HighEntropy(s, hexOK) {
		*hits = append(*hits, Hit{path, "high-entropy value redacted"})
		return Redacted, true
	}
	return s, false
}

func walk(v reflect.Value, path, key string, hits, fatal *[]Hit) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			walk(v.Elem(), path, key, hits, fatal)
		}
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			name := strings.Split(f.Tag.Get("json"), ",")[0]
			if name == "-" {
				continue
			}
			if name == "" {
				name = f.Name
			}
			walk(v.Field(i), path+"."+name, name, hits, fatal)
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			walk(v.Index(i), fmt.Sprintf("%s[%d]", path, i), key, hits, fatal)
		}
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String {
			return
		}
		for _, mk := range v.MapKeys() {
			p := path + "." + mk.String()
			// The key itself is data too (a label name, a volume name).
			if _, ok := FindKnown(mk.String()); ok {
				name, _ := FindKnown(mk.String())
				*fatal = append(*fatal, Hit{p, name})
			}
			ev := v.MapIndex(mk)
			if ev.Kind() == reflect.String {
				if ns, changed := check(ev.String(), p, mk.String(), hits, fatal); changed {
					v.SetMapIndex(mk, reflect.ValueOf(ns).Convert(ev.Type()))
				}
			} else {
				cp := reflect.New(ev.Type()).Elem()
				cp.Set(ev)
				walk(cp, p, mk.String(), hits, fatal)
				v.SetMapIndex(mk, cp)
			}
		}
	case reflect.String:
		if ns, changed := check(v.String(), path, key, hits, fatal); changed && v.CanSet() {
			v.SetString(ns)
		}
	}
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}
