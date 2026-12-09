package host

import (
	"os/exec"
	"testing"
)

// The output cap must really apply: with an embedded bytes.Buffer, os/exec's io.Copy used ReadFrom
// and bypassed Write, so everything was kept.
func TestOutputCapIsEnforcedWhenUsedByOsExec(t *testing.T) {
	cmd := exec.Command("sh", "-c", "head -c 140000 /dev/zero")
	var out capBuffer
	out.max = 16 << 10
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 16<<10 || !out.over {
		t.Errorf("kept %d bytes, over=%v: the cap does not apply", out.Len(), out.over)
	}
}
