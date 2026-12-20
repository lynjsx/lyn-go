package lyn

import (
	"io"
	"os"
	"sync"
)

// envDevParent is set by `lyn serve` on the app it starts. The app's standard input is then a pipe that
// `lyn serve` holds open and never writes to.
const envDevParent = "LYN_DEV_PARENT"

var devParentOnce sync.Once

// exitWithDevParent ends the app when the `lyn serve` that started it ends, however that happened. Without it,
// a `lyn serve` that was killed leaves its app running.
func exitWithDevParent() {
	if os.Getenv(envDevParent) != "stdin" {
		return
	}
	devParentOnce.Do(func() {
		_ = os.Unsetenv(envDevParent) // not for the programs this app starts
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			os.Exit(0)
		}()
	})
}
