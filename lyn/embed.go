package lyn

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// builtFor is "production" in a binary that `lyn build` made (set by the linker).
var builtFor string

var (
	embedMu    sync.RWMutex
	embedFiles fs.FS
	embedBase  string // the folder those files are in, as the app sees it
	embedTags  = map[string]string{}
)

// Embed gives the app the files that `lyn build` put into its binary: lyn.json, public/ and the .sql migrations, by
// their paths below the app's folder. They count where the folder on the disk isn't there, so that the one file is
// all a server needs. The code that calls it is written by `lyn build`.
func Embed(files fs.FS) {
	embedMu.Lock()
	defer embedMu.Unlock()
	embedFiles, embedBase = files, ""
	embedTags = map[string]string{}
}

func setEmbedBase(dir string) {
	embedMu.Lock()
	defer embedMu.Unlock()
	embedBase = dir
}

// EmbeddedDir returns the files of dir that are in the binary, when there is no such folder on the disk. ok is false
// when the folder is there, or the binary has nothing of it.
func EmbeddedDir(dir string) (files fs.FS, ok bool) {
	embedMu.RLock()
	files, base := embedFiles, embedBase
	embedMu.RUnlock()
	if files == nil {
		return nil, false
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		return nil, false
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, false
	}
	if base == "" {
		base, _ = os.Getwd()
	}
	rel, err := filepath.Rel(base, abs)
	if err != nil {
		return nil, false
	}
	sub, err := fs.Sub(files, filepath.ToSlash(rel))
	if err != nil { // outside the app's folder
		return nil, false
	}
	if info, err := fs.Stat(sub, "."); err != nil || !info.IsDir() {
		return nil, false
	}
	return sub, true
}

// embeddedConfig is the lyn.json in the binary, or nil.
func embeddedConfig() []byte {
	embedMu.RLock()
	defer embedMu.RUnlock()
	if embedFiles == nil {
		return nil
	}
	b, _ := fs.ReadFile(embedFiles, "lyn.json")
	return b
}

// serveEmbedded answers a request for rel, a clean path that publicPathAllowed let through, from the binary's pub folder.
func serveEmbedded(w http.ResponseWriter, r *http.Request, pub, rel string) bool {
	files, ok := EmbeddedDir(pub)
	if !ok {
		return false
	}
	b, err := fs.ReadFile(files, rel)
	if err != nil { // (a folder too)
		return false
	}
	embedMu.Lock()
	tag := embedTags[rel]
	if tag == "" {
		sum := sha256.Sum256(b)
		tag = `"` + hex.EncodeToString(sum[:8]) + `"`
		embedTags[rel] = tag
	}
	embedMu.Unlock()
	w.Header().Set("Etag", tag) // the files in a binary have no time of change
	http.ServeContent(w, r, path.Base(rel), time.Time{}, bytes.NewReader(b))
	return true
}

func missingFolder(dir string) bool {
	_, err := os.Stat(dir)
	return errors.Is(err, fs.ErrNotExist)
}

// plainPath is the one path a public file is served at.
func plainPath(cleaned string) string {
	return "/" + strings.TrimLeft(filepath.ToSlash(cleaned), "/")
}
