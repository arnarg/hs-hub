// Package atomicfile replaces files so readers never observe a partial
// write.
package atomicfile

import (
	"bytes"
	"os"
	"path/filepath"
)

// Write writes data to a temporary file next to path and renames it into
// place, so readers never observe a partial file. File watchers such as
// Headscale's and Prometheus' see the rename.
func Write(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // no-op after a successful rename

	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// WriteIfChanged writes data like Write unless path already holds exactly
// data, and reports whether it wrote. It compares with what is on disk
// rather than what was last written, so a deleted or hand-edited file is
// repaired on the next call.
func WriteIfChanged(path string, data []byte, mode os.FileMode) (bool, error) {
	if cur, err := os.ReadFile(path); err == nil && bytes.Equal(cur, data) {
		return false, nil
	}
	if err := Write(path, data, mode); err != nil {
		return false, err
	}
	return true, nil
}
