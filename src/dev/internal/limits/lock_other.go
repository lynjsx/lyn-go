//go:build !linux

package limits

import (
	"errors"
	"runtime"
)

// lock has nothing to do on macOS, where the process runs in the system's own sandbox (demoCommand).
func lock() error {
	if runtime.GOOS == "darwin" {
		return nil
	}
	return errors.New("Lyn knows no sandbox of " + runtime.GOOS)
}
