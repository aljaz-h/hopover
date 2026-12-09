// Package review finds old IP addresses and domain names in the copied
// configuration on the NEW server, proposes before/after changes, and applies
// only the ones the user approved. Planning is read-only.
package review

import (
	"net"
	"strings"
)

func isDigit(b byte) bool { return b >= '0' && b <= '9' }
func isHex(b byte) bool {
	return isDigit(b) || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}
func isAlnum(b byte) bool {
	return isDigit(b) || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// ReplaceIP replaces whole-token occurrences of ip (IPv4 or IPv6) in s.
// 10.0.0.1 does not match inside 10.0.0.15 or 110.0.0.1; IPv6 matches are
// case-insensitive and must not touch longer addresses.
func ReplaceIP(s, old, repl string) (string, int) {
	if old == "" || old == repl {
		return s, 0
	}
	v6 := strings.Contains(old, ":")
	return replaceAll(s, old, repl, func(s string, i, j int) bool {
		if v6 {
			if i > 0 && (isHex(s[i-1]) || s[i-1] == ':' || s[i-1] == '.') {
				return false
			}
			if j < len(s) && (isHex(s[j]) || s[j] == ':' && j+1 < len(s) && isHex(s[j+1]) || s[j] == '.' && j+1 < len(s) && isDigit(s[j+1])) {
				return false
			}
			return true
		}
		if i > 0 && (isDigit(s[i-1]) || s[i-1] == '.' && i > 1 && isDigit(s[i-2])) {
			return false
		}
		if j < len(s) && (isDigit(s[j]) || s[j] == '.' && j+1 < len(s) && isDigit(s[j+1])) {
			return false
		}
		return true
	})
}

// ReplaceDomain replaces old (and its subdomains) with repl. app.old.com
// becomes app.new.com; old.com.evil.org and notold.com are left alone.
func ReplaceDomain(s, old, repl string) (string, int) {
	if old == "" || old == repl {
		return s, 0
	}
	return replaceAll(s, old, repl, func(s string, i, j int) bool {
		if i > 0 && (isAlnum(s[i-1]) || s[i-1] == '-' || s[i-1] == '_') {
			return false // part of a longer name: notold.com
		}
		if j < len(s) && (isAlnum(s[j]) || s[j] == '-' || s[j] == '_') {
			return false
		}
		if j+1 < len(s) && s[j] == '.' && isAlnum(s[j+1]) {
			return false // old.com.evil.org
		}
		return true
	})
}

func replaceAll(s, old, repl string, ok func(s string, i, j int) bool) (string, int) {
	hay, needle := asciiLower(s), asciiLower(old)
	var b strings.Builder
	n, pos := 0, 0
	for {
		k := strings.Index(hay[pos:], needle)
		if k < 0 {
			break
		}
		i := pos + k
		j := i + len(needle)
		b.WriteString(s[pos:i])
		if ok(s, i, j) {
			b.WriteString(repl)
			n++
		} else {
			b.WriteString(s[i:j])
		}
		pos = j
	}
	b.WriteString(s[pos:])
	return b.String(), n
}

// NormIP returns the canonical form of an IP, or "" when s is not one.
func NormIP(s string) string {
	ip := net.ParseIP(strings.Trim(s, "[]"))
	if ip == nil {
		return ""
	}
	return ip.String()
}

// asciiLower lower-cases ASCII letters only, so every byte keeps its offset. strings.ToLower
// changes the length of some characters, which made offsets found in the copy wrong for the
// original line.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
