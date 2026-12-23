// Package source says which files are Lyn's: Card.lyng and Card.lgo are the same kind of file.
package source

import (
	"os"
	"path/filepath"
	"strings"
)

const (
	Lyng = ".lyng"
	Lgo  = ".lgo"
)

// Extensions are the endings of Lyn's source files. Exactly these: Card.LGO, Card.lgo~ and .lgo are no sources.
var Extensions = []string{Lyng, Lgo}

// Ext is the ending of the source file path, or "" when it is no source file.
func Ext(path string) string {
	name := filepath.Base(path)
	for _, ext := range Extensions {
		if len(name) > len(ext) && strings.HasSuffix(name, ext) && strings.HasSuffix(path, ext) {
			return ext
		}
	}
	return ""
}

// Is reports whether path names a source file.
func Is(path string) bool { return Ext(path) != "" }

// Trim is path without a source file's ending.
func Trim(path string) string { return strings.TrimSuffix(path, Ext(path)) }

// Endings of the generated files. Each source has its own, so card.lyng and card.lgo never write the same file, and no
// part of the name may be one that Go gives a meaning (card.lgo_lyn.go would be, for card_linux.lgo).
const (
	generatedLyng = "_lyn.go"
	generatedLgo  = "_lgo.go"
)

// GoFile is the name of the Go file generated from the source file path.
func GoFile(path string) string {
	switch Ext(path) {
	case Lyng:
		return strings.TrimSuffix(path, Lyng) + generatedLyng
	case Lgo:
		return strings.TrimSuffix(path, Lgo) + generatedLgo
	}
	return path + generatedLyng
}

// IsGenerated reports whether name is one that GoFile gives, or the file that wires an app together.
func IsGenerated(name string) bool {
	return strings.HasSuffix(name, generatedLyng) || strings.HasSuffix(name, generatedLgo) || name == "lyn_app_gen.go"
}

// Existing is the source file that is there under path or under its name with the other ending, else "".
func Existing(path string) string {
	for _, ext := range append([]string{Ext(path)}, Extensions...) {
		file := Trim(path) + ext
		if _, err := os.Lstat(file); err == nil && Is(file) {
			return file
		}
	}
	return ""
}
