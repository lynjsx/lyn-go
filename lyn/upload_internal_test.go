package lyn

import (
	"bytes"
	"errors"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"
	"testing"
)

var errBrokenUpload = errors.New("broken upload source")

// brokenSource opens a reader that yields prefix and then fails.
type brokenSource struct {
	openErr error
	prefix  []byte
}

func (s brokenSource) Open() (multipart.File, error) {
	if s.openErr != nil {
		return nil, s.openErr
	}
	return &brokenFile{r: bytes.NewReader(s.prefix)}, nil
}

// brokenFile deliberately has no WriteTo, so io.Copy goes through Read.
type brokenFile struct{ r *bytes.Reader }

func (b *brokenFile) Read(p []byte) (int, error) {
	if b.r.Len() == 0 {
		return 0, errBrokenUpload
	}
	return b.r.Read(p)
}

func (b *brokenFile) ReadAt(p []byte, off int64) (int, error) { return b.r.ReadAt(p, off) }

func (b *brokenFile) Seek(off int64, whence int) (int64, error) { return b.r.Seek(off, whence) }

func (b *brokenFile) Close() error { return nil }

func TestUploadReadErrorsInternal(t *testing.T) {
	// Read failures while building the UploadedFile give a generic 400.
	for _, memLimit := range []int64{1 << 20, -1} {
		_, err := newUploadedFile("f", "a.txt", "", 10, brokenSource{}, memLimit)
		if err == nil || err.Error() != "Failed to read uploaded file" {
			t.Fatalf("memLimit %d: err = %v", memLimit, err)
		}
	}

	// A spooled file whose source breaks after construction.
	f := &UploadedFile{Name: "a.txt", Size: 10, src: brokenSource{prefix: []byte("abc")}}
	if _, err := f.Bytes(); !errors.Is(err, errBrokenUpload) {
		t.Fatalf("Bytes err = %v", err)
	}
	if f.Hash() != "" {
		t.Fatal("Hash of an unreadable file should be empty")
	}
	dst := filepath.Join(t.TempDir(), "out.bin")
	if err := f.SaveTo(dst); !errors.Is(err, errBrokenUpload) {
		t.Fatalf("SaveTo err = %v", err)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatal("SaveTo must remove a partly written file")
	}
	g := &UploadedFile{Name: "b.txt", Size: 1, src: brokenSource{openErr: io.ErrClosedPipe}}
	if _, err := g.Open(); err != io.ErrClosedPipe || g.Hash() != "" {
		t.Fatalf("Open err = %v", err)
	}
	if uploadMemoryLimit(0) != DefaultUploadMemoryLimit || uploadMemoryLimit(-5) != -1 || uploadMemoryLimit(42) != 42 {
		t.Fatal("uploadMemoryLimit")
	}
}
