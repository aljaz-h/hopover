package review

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// strings.ToLower changes the byte length of some characters (İ becomes three bytes), which made
// offsets found in the lower-cased copy wrong for the original line.
func TestReplaceKeepsOffsetsWithNonASCIICharacters(t *testing.T) {
	line := strings.Repeat("İ", 12) + " 1.2.3.4"
	got, n := ReplaceIP(line, "1.2.3.4", "5.6.7.8")
	if n != 1 || got != strings.Repeat("İ", 12)+" 5.6.7.8" {
		t.Errorf("ReplaceIP garbled the line: %q (%d)", got, n)
	}
	got, n = ReplaceDomain("ÀÀÀ APP.OLD.COM:80", "old.com", "new.com")
	if n != 1 || got != "ÀÀÀ APP.new.com:80" {
		t.Errorf("ReplaceDomain: %q (%d)", got, n)
	}
	if got, n = ReplaceDomain("İİİİİİİİİ OLD.com", "old.com", "new.com"); n != 1 || !strings.HasSuffix(got, " new.com") || !utf8.ValidString(got) {
		t.Errorf("a later match must still be found and the text must stay valid UTF-8: %q", got)
	}
}
