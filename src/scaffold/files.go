package scaffold

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ErrFileExists is returned (wrapped) when a scaffold target already exists and Force is off.
var ErrFileExists = errors.New("file already exists (use --force to overwrite)")

// WriteNewFile creates path exclusively (O_CREATE|O_EXCL) unless force is set. With force, a symbolic link in its
// place is replaced: the file it points to, maybe outside the project, isn't written.
func WriteNewFile(path string, content []byte, force bool) error {
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if force {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
		if fi, err := os.Lstat(path); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			if err := os.Remove(path); err != nil {
				return err
			}
		}
	}
	mode := fs.FileMode(0o644)
	if filepath.Base(path) == ".env" { // it has the app's key
		mode = 0o600
	}
	f, err := os.OpenFile(path, flags, mode)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%s: %w", path, ErrFileExists)
		}
		return err
	}
	if mode == 0o600 {
		_ = f.Chmod(mode) // one that was there already
	}
	_, werr := f.Write(content)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// ConfinedPath joins rel onto root and guarantees the result stays inside root.
func ConfinedPath(root string, rel ...string) (string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	full := filepath.Join(append([]string{absRoot}, rel...)...)
	r, err := filepath.Rel(absRoot, full)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) || filepath.IsAbs(r) {
		return "", fmt.Errorf("refusing to write outside the project: %s", full)
	}
	return full, nil
}
