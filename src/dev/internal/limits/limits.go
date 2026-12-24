// Package limits is part of the program that renders a remote component's demo: Lyn Studio copies these files into the
// demo's app (src/dev/studio_demo.go), where they run before any code of the demo.
package limits

import (
	"os"
	"runtime"
	"time"
)

// Page is where the page goes. What the demo prints goes to standard error, and not into the page.
var Page = os.Stdout

const maxMemory = 512 // MB

// Begin sets what holds for the rest of the process: standard output is Page's alone, and the program ends when it takes
// more memory than a page could need. (The time limit is Studio's.)
func Begin() {
	os.Stdout = os.Stderr
	go func() {
		var m runtime.MemStats
		for ; ; time.Sleep(50 * time.Millisecond) {
			if runtime.ReadMemStats(&m); m.Sys-m.HeapReleased > maxMemory<<20 {
				_, _ = os.Stderr.WriteString("it takes more than 512 MB of memory\n")
				os.Exit(1)
			}
		}
	}()
}

// Lock takes from this process, for good, all that rendering a page doesn't need. Without that the demo isn't run.
func Lock() {
	if err := lock(); err != nil {
		_, _ = os.Stderr.WriteString("this system can't keep a demo from files and connections, so it isn't run: " + err.Error() + "\n")
		os.Exit(1)
	}
}
