package backup

import "testing"

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		s    Signals
		want string
	}{
		{"pg_dump scheduled", Signals{Strong: true, Scheduled: true}, "high"},
		{"pg_dump not scheduled", Signals{Strong: true}, "medium"},
		{"restic scheduled", Signals{Strong: true, Scheduled: true, NameLike: true}, "high"},

		{"tar alone", Signals{Weak: true}, "low"},
		{"tar scheduled only", Signals{Weak: true, Scheduled: true}, "low"},
		{"tar with existing archives only", Signals{Weak: true, Scheduled: true, OutputFiles: true}, "low"},
		{"tar with backup-like name, not scheduled", Signals{Weak: true, NameLike: true}, "medium"},
		{"tar with backup-like name, scheduled", Signals{Weak: true, NameLike: true, Scheduled: true}, "high"},
		{"rsync with backup-like destination, scheduled", Signals{Weak: true, DestLike: true, Scheduled: true}, "high"},
		{"rsync with dated output, scheduled", Signals{Weak: true, Dated: true, Scheduled: true}, "high"},
		{"rsync with dated output, not scheduled", Signals{Weak: true, Dated: true}, "medium"},

		{"rclone alone", Signals{Transfer: true}, "low"},
		{"rclone scheduled", Signals{Transfer: true, Scheduled: true}, "medium"},
		{"rclone scheduled with backup-like destination", Signals{Transfer: true, Scheduled: true, DestLike: true}, "high"},

		{"name only", Signals{NameLike: true}, "low"},
		{"name, scheduled, dated", Signals{NameLike: true, Scheduled: true, Dated: true}, "medium"},
		{"nothing", Signals{}, ""},
		{"scheduled only", Signals{Scheduled: true}, ""},
	}
	for _, c := range cases {
		if got := Classify(c.s); got != c.want {
			t.Errorf("%s: Classify(%+v) = %q, want %q", c.name, c.s, got, c.want)
		}
	}
}

func TestTarOrRsyncNeverHighWithoutAnotherSignal(t *testing.T) {
	// Exhaustive: every combination of signals for weak-tool-only candidates.
	for mask := 0; mask < 1<<5; mask++ {
		s := Signals{Weak: true, Scheduled: mask&1 != 0, NameLike: mask&2 != 0, DestLike: mask&4 != 0, Dated: mask&8 != 0, OutputFiles: mask&16 != 0}
		if Classify(s) == "high" && !(s.NameLike || s.DestLike || s.Dated) {
			t.Errorf("high without a corroborating signal: %+v", s)
		}
	}
}
