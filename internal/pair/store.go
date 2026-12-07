package pair

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/aljaz-h/hopover/internal/selection"
)

// StoreReport checks a received report and writes it with mode 0600. It never replaces an existing
// file: a selection that was made from that report would stop matching it.
func StoreReport(dest string, b []byte) (Ack, error) {
	if len(b) == 0 || len(b) > MaxReportBytes {
		return Ack{}, errors.New("the report is empty or too large")
	}
	dir := filepath.Dir(dest)
	tmp, err := os.CreateTemp(dir, ".hopover-received-*")
	if err != nil {
		return Ack{}, fmt.Errorf("cannot write in %s: %v", dir, err)
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return Ack{}, err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return Ack{}, err
	}
	if err := tmp.Close(); err != nil {
		return Ack{}, err
	}
	if _, err := selection.LoadReport(tmp.Name()); err != nil {
		return Ack{}, errors.New("this is not a Hopover report this version can read")
	}
	target := dest
	if err := os.Link(tmp.Name(), target); err != nil {
		if !os.IsExist(err) {
			return Ack{}, err
		}
		target = dest + ".received-" + time.Now().UTC().Format("20060102T150405Z")
		if err := os.Link(tmp.Name(), target); err != nil {
			return Ack{}, err
		}
		return Ack{OK: true, Path: target, Note: "a report already existed, so this one was saved next to it"}, nil
	}
	return Ack{OK: true, Path: target}, nil
}
