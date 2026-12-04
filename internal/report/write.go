package report

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// Write stores the report as indented JSON with mode 0600. It refuses to
// follow a symlink or overwrite anything that is not a regular file.
func Write(path string, r *Report) error {
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("%s exists and is not a regular file", path)
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, fs.FileMode(0o600))
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// JSON returns the indented JSON form.
func JSON(r *Report) ([]byte, error) { return json.MarshalIndent(r, "", "  ") }
