//go:build unix

package db

import (
	"fmt"
	"os"
	"syscall"
)

// fileNumber is the number of a file on this computer, which it keeps when it is moved.
func fileNumber(info os.FileInfo) string {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprint(st.Dev, " ", st.Ino)
}
