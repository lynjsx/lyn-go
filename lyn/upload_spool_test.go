package lyn_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

// spoolTempDir points os.TempDir (used by the multipart parser) at a fresh empty
// directory so tests can see which temporary files exist.
func spoolTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	return dir
}

func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

type testPart struct {
	field, filename, ct string
	data                []byte
}

func multipartParts(t *testing.T, parts ...testPart) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, p := range parts {
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, p.field, p.filename))
		if p.ct != "" {
			h.Set("Content-Type", p.ct)
		}
		w, err := mw.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(p.data)
	}
	_ = mw.Close()
	return &buf, mw.FormDataContentType()
}

func pngPayload(n int) []byte {
	data := bytes.Repeat([]byte{0xAB}, n)
	copy(data, []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0x0d, 'I', 'H', 'D', 'R'})
	return data
}

func sha(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func postUpload(app *lyn.App, path string, body io.Reader, ct string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	return rec
}

func TestUploadSpoolsLargeFilesToDisk(t *testing.T) {
	tmp := spoolTempDir(t)
	out := t.TempDir()
	app, rt := newSecApp(t)
	app.UploadMemoryLimit = 1024

	small := []byte("small text file")
	large := pngPayload(5000)
	var kept *lyn.UploadedFile
	var during []string
	rt.RegisterEndpoint(lyn.EndpointRoute{Name: "Upload", Method: http.MethodPost, Pattern: "/upload",
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			s, _ := lyn.UploadedFileFromContext(ctx, "small")
			l, _ := lyn.UploadedFileFromContext(ctx, "large")
			during = dirEntries(t, tmp)
			kept = l

			if s.Data == nil || string(s.Data) != string(small) || s.Size != int64(len(small)) {
				t.Errorf("small file: Data=%q Size=%d", s.Data, s.Size)
			}
			if l.Data != nil || l.Size != int64(len(large)) || l.MIME != "image/png" || !l.IsValid() || l.Field != "large" {
				t.Errorf("large file: Data=%d bytes Size=%d MIME=%q valid=%v", len(l.Data), l.Size, l.MIME, l.IsValid())
			}

			r, err := l.Open()
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			got, _ := io.ReadAll(r)
			_ = r.Close()
			if !bytes.Equal(got, large) {
				t.Error("Open returned wrong content")
			}
			if b, err := l.Bytes(); err != nil || !bytes.Equal(b, large) {
				t.Errorf("Bytes: %v", err)
			}
			if !bytes.Equal(l.Contents(), large) || l.Hash() != sha(large) {
				t.Error("Contents/Hash mismatch")
			}
			dst := filepath.Join(out, "nested", "dir", "pic.png")
			if err := l.SaveTo(dst); err != nil {
				t.Fatalf("SaveTo: %v", err)
			}
			if saved, _ := os.ReadFile(dst); !bytes.Equal(saved, large) {
				t.Error("SaveTo wrote wrong content")
			}
			// In-memory files work through the same API.
			if b, err := s.Bytes(); err != nil || !bytes.Equal(b, small) {
				t.Errorf("small Bytes: %v", err)
			}
			r, _ = s.Open()
			got, _ = io.ReadAll(r)
			_ = r.Close()
			if !bytes.Equal(got, small) {
				t.Error("small Open content")
			}

			// Validate works on the spooled file without loading it.
			rules := []struct {
				rules lyn.UploadRules
				ok    bool
			}{
				{lyn.UploadRules{MaxBytes: 10000, AllowedMIMEs: []string{"image/*"}, AllowedExtensions: []string{"png"}}, true},
				{lyn.UploadRules{MaxBytes: 4000}, false},
				{lyn.UploadRules{AllowedMIMEs: []string{"text/plain"}}, false},
				{lyn.UploadRules{AllowedExtensions: []string{"jpg"}}, false},
			}
			for i, c := range rules {
				if err := l.Validate(c.rules); (err == nil) != c.ok {
					t.Errorf("Validate case %d: %v", i, err)
				}
			}
			return "ok", nil
		}})

	body, ct := multipartParts(t,
		testPart{"small", "notes.txt", "text/plain", small},
		testPart{"large", "pic.png", "application/octet-stream", large})
	if rec := postUpload(app, "/upload", body, ct); rec.Code != http.StatusOK {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body.String())
	}
	if len(during) == 0 {
		t.Fatal("expected the large file in a temporary file while the request runs")
	}
	if left := dirEntries(t, tmp); len(left) != 0 {
		t.Fatalf("temporary files leaked: %v", left)
	}
	// After the request the spooled content is gone.
	if _, err := kept.Open(); err == nil {
		t.Fatal("Open after the request should fail")
	}
	if _, err := kept.Bytes(); err == nil || kept.Contents() != nil || kept.Hash() != "" {
		t.Fatal("Bytes/Contents/Hash after the request should fail")
	}
	if err := kept.SaveTo(filepath.Join(out, "late.png")); err == nil {
		t.Fatal("SaveTo after the request should fail")
	}
}

func TestUploadNegativeMemoryLimitSpoolsEverything(t *testing.T) {
	tmp := spoolTempDir(t)
	app, rt := newSecApp(t)
	app.UploadMemoryLimit = -1
	rt.RegisterEndpoint(lyn.EndpointRoute{Name: "Upload", Method: http.MethodPost, Pattern: "/upload",
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			a, _ := lyn.UploadedFileFromContext(ctx, "a")
			e, _ := lyn.UploadedFileFromContext(ctx, "empty")
			if a.Data != nil || a.Size != 3 || !a.IsValid() {
				t.Errorf("tiny file should be spooled: %+v", a)
			}
			if b, err := a.Bytes(); err != nil || string(b) != "abc" || a.Hash() != sha([]byte("abc")) {
				t.Errorf("tiny Bytes = %q, %v", b, err)
			}
			if e.Data != nil || e.Size != 0 || !e.IsValid() || e.MIME != "application/octet-stream" {
				t.Errorf("empty file: %+v", e)
			}
			if b, err := e.Bytes(); err != nil || len(b) != 0 {
				t.Errorf("empty Bytes = %q, %v", b, err)
			}
			return "ok", nil
		}})
	body, ct := multipartParts(t, testPart{"a", "a.txt", "text/plain", []byte("abc")}, testPart{"empty", "e.bin", "", nil})
	if rec := postUpload(app, "/upload", body, ct); rec.Code != http.StatusOK {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body.String())
	}
	if left := dirEntries(t, tmp); len(left) != 0 {
		t.Fatalf("temporary files leaked: %v", left)
	}
}

func TestUploadDefaultMemoryLimit(t *testing.T) {
	tmp := spoolTempDir(t)
	app, rt := newSecApp(t)
	big := bytes.Repeat([]byte("z"), int(lyn.DefaultUploadMemoryLimit)+1)
	limit := make([]byte, lyn.DefaultUploadMemoryLimit)
	rt.RegisterEndpoint(lyn.EndpointRoute{Name: "Upload", Method: http.MethodPost, Pattern: "/upload",
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			b, _ := lyn.UploadedFileFromContext(ctx, "big")
			e, _ := lyn.UploadedFileFromContext(ctx, "exact")
			if b.Data != nil || b.Size != int64(len(big)) {
				t.Errorf("file over 8 MiB should be spooled: Data=%d Size=%d", len(b.Data), b.Size)
			}
			if e.Data == nil || e.Size != lyn.DefaultUploadMemoryLimit {
				t.Errorf("file of exactly 8 MiB should stay in memory: Size=%d", e.Size)
			}
			return "ok", nil
		}})
	body, ct := multipartParts(t, testPart{"big", "big.txt", "", big}, testPart{"exact", "exact.bin", "", limit})
	if rec := postUpload(app, "/upload", body, ct); rec.Code != http.StatusOK {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body.String())
	}
	if left := dirEntries(t, tmp); len(left) != 0 {
		t.Fatalf("temporary files leaked: %v", left)
	}

	// UploadedFileFromHeader applies the same default threshold.
	body, ct = multipartParts(t, testPart{"big", "big.txt", "", big})
	req := httptest.NewRequest(http.MethodPost, "/", body)
	req.Header.Set("Content-Type", ct)
	if err := req.ParseMultipartForm(0); err != nil {
		t.Fatal(err)
	}
	uf, err := lyn.UploadedFileFromHeader("big", req.MultipartForm.File["big"][0])
	if err != nil || uf.Data != nil || uf.Size != int64(len(big)) || uf.Hash() != sha(big) {
		t.Fatalf("UploadedFileFromHeader large: %+v %v", uf, err)
	}
	_ = req.MultipartForm.RemoveAll()
	if left := dirEntries(t, tmp); len(left) != 0 {
		t.Fatalf("temporary files leaked: %v", left)
	}
}

func TestUploadTempFilesRemovedOnErrorPanicAndOversize(t *testing.T) {
	tmp := spoolTempDir(t)
	app, rt := newSecApp(t)
	app.UploadMemoryLimit = 512
	var spooled bool
	rt.RegisterEndpoint(lyn.EndpointRoute{Name: "Fail", Method: http.MethodPost, Pattern: "/fail",
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			f, ok := lyn.UploadedFileFromContext(ctx, "file")
			spooled = ok && f.Data == nil
			return nil, lyn.NewRpcError("nope", http.StatusConflict)
		}})
	rt.RegisterEndpoint(lyn.EndpointRoute{Name: "Panic", Method: http.MethodPost, Pattern: "/panic",
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			if f, ok := lyn.UploadedFileFromContext(ctx, "file"); !ok || f.Data != nil {
				t.Error("expected a spooled file")
			}
			panic("boom")
		}})

	payload := bytes.Repeat([]byte("p"), 4096)
	body, ct := multipartParts(t, testPart{"file", "a.bin", "", payload}, testPart{"file", "b.bin", "", payload})
	if rec := postUpload(app, "/fail", body, ct); rec.Code != http.StatusConflict || !spooled {
		t.Fatalf("fail: %d %s spooled=%v", rec.Code, rec.Body.String(), spooled)
	}
	if left := dirEntries(t, tmp); len(left) != 0 {
		t.Fatalf("temporary files leaked after handler error: %v", left)
	}
	body, ct = multipartParts(t, testPart{"file", "a.bin", "", payload})
	if rec := postUpload(app, "/panic", body, ct); rec.Code != http.StatusInternalServerError {
		t.Fatalf("panic: %d %s", rec.Code, rec.Body.String())
	}
	if left := dirEntries(t, tmp); len(left) != 0 {
		t.Fatalf("temporary files leaked after panic: %v", left)
	}

	// MaxUploadBytes still answers 413 and the partly spooled body is cleaned up.
	app.MaxUploadBytes = 3000
	body, ct = multipartParts(t, testPart{"file", "a.bin", "", payload})
	if rec := postUpload(app, "/fail", body, ct); rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "Upload too large") {
		t.Fatalf("oversize: %d %s", rec.Code, rec.Body.String())
	}
	if left := dirEntries(t, tmp); len(left) != 0 {
		t.Fatalf("temporary files leaked after 413: %v", left)
	}
}

func TestUploadConcurrentSpooledRequests(t *testing.T) {
	tmp := spoolTempDir(t)
	app, rt := newSecApp(t)
	app.UploadMemoryLimit = 2048
	rt.RegisterEndpoint(lyn.EndpointRoute{Name: "Upload", Method: http.MethodPost, Pattern: "/upload",
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			l, _ := lyn.UploadedFileFromContext(ctx, "large")
			s, _ := lyn.UploadedFileFromContext(ctx, "small")
			if l.Data != nil || s.Data == nil {
				return nil, lyn.NewRpcError("wrong storage", http.StatusInternalServerError)
			}
			return map[string]string{"large": l.Hash(), "small": s.Hash()}, nil
		}})

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			large := bytes.Repeat([]byte{byte(i)}, 8192+i)
			small := []byte(fmt.Sprintf("small-%d", i))
			body, ct := multipartParts(t, testPart{"large", "l.bin", "", large}, testPart{"small", "s.txt", "", small})
			rec := postUpload(app, "/upload", body, ct)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), sha(large)) || !strings.Contains(rec.Body.String(), sha(small)) {
				t.Errorf("request %d: %d %s", i, rec.Code, rec.Body.String())
			}
		}()
	}
	wg.Wait()
	if left := dirEntries(t, tmp); len(left) != 0 {
		t.Fatalf("temporary files leaked: %v", left)
	}
}

func TestUploadedFileOpenBytesSaveToEdgeCases(t *testing.T) {
	var nilFile *lyn.UploadedFile
	if _, err := nilFile.Open(); err == nil {
		t.Fatal("nil Open should fail")
	}
	if _, err := nilFile.Bytes(); err == nil || nilFile.Contents() != nil {
		t.Fatal("nil Bytes should fail")
	}
	empty := &lyn.UploadedFile{Name: "x.txt"}
	if _, err := empty.Open(); err == nil || empty.IsValid() {
		t.Fatal("file without content should not open or be valid")
	}
	if err := empty.SaveTo(filepath.Join(t.TempDir(), "x")); err == nil {
		t.Fatal("SaveTo without content should fail")
	}

	f := lyn.FakeUploadedFile("doc.txt", []byte("hello"), "text/plain")
	r, err := f.Open()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Seek(1, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	rest, _ := io.ReadAll(r)
	buf := make([]byte, 2)
	if _, err := r.ReadAt(buf, 3); err != nil || string(rest) != "ello" || string(buf) != "lo" || r.Close() != nil {
		t.Fatalf("in-memory Open: %q %q %v", rest, buf, err)
	}

	dir := t.TempDir()
	dst := filepath.Join(dir, "out.txt")
	if err := os.WriteFile(dst, []byte("previous longer content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.SaveTo(dst); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "hello" {
		t.Fatalf("SaveTo should truncate: %q", got)
	}
	// Parent "directory" is a file: MkdirAll fails.
	if err := f.SaveTo(filepath.Join(dst, "child.txt")); err == nil {
		t.Fatal("SaveTo under a file should fail")
	}
	// Destination is a directory: OpenFile fails.
	if err := f.SaveTo(dir); err == nil {
		t.Fatal("SaveTo onto a directory should fail")
	}
}
