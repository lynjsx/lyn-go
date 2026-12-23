//go:build !unix

package db

import "os"

func fileNumber(os.FileInfo) string { return "" }
