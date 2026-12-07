package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestPairJoinNeedsAddressAndAValidCode(t *testing.T) {
	var out, errb bytes.Buffer
	if code := pairCmd([]string{"join"}, strings.NewReader(""), &out, &errb); code != 1 || !strings.Contains(errb.String(), "--to") {
		t.Errorf("%d %s", code, errb.String())
	}
	errb.Reset()
	if code := pairCmd([]string{"join", "--to", "nonsense"}, strings.NewReader("x\n"), &out, &errb); code != 1 || !strings.Contains(errb.String(), "HOST:PORT") {
		t.Errorf("%d %s", code, errb.String())
	}
	errb.Reset()
	if code := pairCmd([]string{"join", "--to", "127.0.0.1:1"}, strings.NewReader("HOP1-AAAAA-BBBBB\n"), &out, &errb); code != 1 || !strings.Contains(errb.String(), "not a valid Hopover code") {
		t.Errorf("a mistyped code must be caught before any connection: %d %s", code, errb.String())
	}
}

func TestPairCodeIsNeverAnArgument(t *testing.T) {
	var out, errb bytes.Buffer
	// a positional argument must not be taken as the code
	if code := pairCmd([]string{"join", "--to", "127.0.0.1:1", "HOP1-AAAAA"}, strings.NewReader(""), &out, &errb); code == 0 {
		t.Error("accepted")
	}
	if strings.Contains(pairUsage, "--code ") {
		t.Error("usage suggests the code goes on the command line")
	}
}
