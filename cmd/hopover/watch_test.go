package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestWatchRefusesBadArguments(t *testing.T) {
	d := t.TempDir()
	for name, args := range map[string][]string{
		"public address": {"watch", "--state", d, "--addr", "0.0.0.0:0"},
		"all interfaces": {"watch", "--state", d, "--addr", ":0"},
		"missing state":  {"watch", "--state", filepath.Join(d, "nope"), "--addr", "127.0.0.1:0"},
	} {
		var so, se bytes.Buffer
		if code := run(args, &so, &se); code != 1 {
			t.Errorf("%s: exit %d", name, code)
		}
		if se.Len() == 0 || strings.Contains(so.String(), "progress page") {
			t.Errorf("%s: no explanation, or it started: %s %s", name, so.String(), se.String())
		}
	}
}
