package main

import "testing"

func TestScanAgainIsOffWithoutRoot(t *testing.T) {
	if canRescan(1000) {
		t.Fatal("a scan without root would replace a good report with one that has no containers")
	}
	if !canRescan(0) {
		t.Fatal("root can rescan")
	}
}
