package render

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// File is one member of an Output Bundle.
type File struct {
	Name string
	Data []byte
	Mode fs.FileMode
}

// WriteBundle creates dir and atomically writes every file into it. Each file
// is written to a temporary sibling, chmodded, synced, and renamed.
func WriteBundle(dir string, files []File) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	for _, file := range files {
		if file.Name == "" || file.Name == "." || file.Name == ".." || filepath.Base(file.Name) != file.Name {
			return fmt.Errorf("invalid output file name %q", file.Name)
		}
		if err := writeAtomic(filepath.Join(dir, file.Name), file.Data, file.Mode); err != nil {
			return fmt.Errorf("write %s: %w", file.Name, err)
		}
	}
	return nil
}

func writeAtomic(path string, data []byte, mode fs.FileMode) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err = tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmpName, path); err != nil {
		return err
	}
	if syncErr := syncDir(filepath.Dir(path)); syncErr != nil && !isUnsupportedDirSync(syncErr) {
		return syncErr
	}
	return nil
}

// isUnsupportedDirSync reports whether a directory fsync error means the
// filesystem does not support it. The rename has already succeeded, so these
// errors are not a durability failure for the Output Bundle.
func isUnsupportedDirSync(err error) bool {
	return errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
