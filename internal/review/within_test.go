package review

import "testing"

func TestWithinHandlesFilesystemRoot(t *testing.T) {
	for _, c := range []struct {
		root, dir string
		want      bool
	}{
		{"/", "/srv/app", true}, {"/", "/", true}, {"/srv", "/srv/app", true}, {"/srv", "/srv", true},
		{"/srv", "/srvx", false}, {"/srv", "/etc", false},
	} {
		if got := within(c.root, c.dir); got != c.want {
			t.Errorf("within(%q,%q)=%v want %v", c.root, c.dir, got, c.want)
		}
	}
}
