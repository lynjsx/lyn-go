package lyn

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/lynjsx/lyn-go/internal/mask"
)

// DefaultMaxUploadMemory is the legacy multipart form memory limit (32 MiB).
//
// Deprecated: endpoint uploads are governed by App.UploadMemoryLimit
// (DefaultUploadMemoryLimit, 8 MiB per file) and App.MaxUploadBytes.
const DefaultMaxUploadMemory int64 = 32 << 20

// DefaultMaxUploadBytes is the default cap on a whole multipart/form-data endpoint
// request body (32 MiB). Override with App.MaxUploadBytes / EndpointOptions.MaxUploadBytes.
const DefaultMaxUploadBytes int64 = 32 << 20

// DefaultUploadMemoryLimit is the default in-memory threshold for one uploaded file
// (8 MiB). Files up to this size are read into UploadedFile.Data; larger files stay
// in a temporary file (Data == nil) that is read through Open, Bytes or SaveTo and
// removed when the request ends. It is also the most file content the multipart
// parser keeps in RAM per request. Override with App.UploadMemoryLimit /
// EndpointOptions.UploadMemoryLimit.
const DefaultUploadMemoryLimit int64 = 8 << 20

// uploadLimit resolves a configured upload cap: 0 = default, negative = unlimited (returns 0).
func uploadLimit(configured int64) int64 {
	switch {
	case configured == 0:
		return DefaultMaxUploadBytes
	case configured < 0:
		return 0
	}
	return configured
}

// uploadMemoryLimit resolves a configured per-file in-memory threshold:
// 0 = DefaultUploadMemoryLimit, negative = keep every file on disk (returns -1).
func uploadMemoryLimit(configured int64) int64 {
	switch {
	case configured == 0:
		return DefaultUploadMemoryLimit
	case configured < 0:
		return -1
	}
	return configured
}

// lazyUploads parses a multipart request body the first time uploaded files are requested.
type lazyUploads struct {
	once  sync.Once
	load  func() (map[string][]*UploadedFile, error)
	files map[string][]*UploadedFile
	err   error
	ran   bool
}

func (l *lazyUploads) get() map[string][]*UploadedFile {
	l.once.Do(func() {
		l.files, l.err = l.load()
		l.ran = true
	})
	return l.files
}

// loadErr returns the parse error, if parsing ran and failed.
func (l *lazyUploads) loadErr() error {
	l.once.Do(func() {}) // synchronise with a concurrent get()
	if !l.ran {
		return nil
	}
	return l.err
}

func withLazyUploads(ctx context.Context, l *lazyUploads) context.Context {
	return context.WithValue(ctx, uploadCtxKey{}, l)
}

// parseUploads parses r's multipart body (already bounded by http.MaxBytesReader)
// into UploadedFiles keyed by form field. memLimit is the resolved per-file in-memory
// threshold (negative = spool every file). The parser keeps at most memLimit bytes of
// file content in RAM; any file part that does not fit is streamed to a temporary
// file, so a file larger than memLimit is never buffered in memory. The caller must
// call r.MultipartForm.RemoveAll() when the request ends.
func parseUploads(r *http.Request, limit, memLimit int64) (map[string][]*UploadedFile, error) {
	mem := max(memLimit, 0)
	if limit > 0 && limit < mem {
		mem = limit
	}
	if err := r.ParseMultipartForm(mem); err != nil {
		return nil, err
	}
	uploaded := make(map[string][]*UploadedFile)
	if r.MultipartForm != nil {
		for field, headers := range r.MultipartForm.File {
			for _, fh := range headers {
				uf, err := newUploadedFile(field, fh.Filename, fh.Header.Get("Content-Type"), fh.Size, fh, memLimit)
				if err != nil {
					return nil, err
				}
				uploaded[field] = append(uploaded[field], uf)
			}
		}
	}
	return uploaded, nil
}

// uploadErrorResponse maps a multipart parsing failure to a client-safe error.
func uploadErrorResponse(err error, debug bool) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return NewRpcError("Upload too large", http.StatusRequestEntityTooLarge)
	}
	var rpcErr *RpcError
	if errors.As(err, &rpcErr) {
		return rpcErr
	}
	msg := "Invalid multipart form"
	if debug {
		msg += ": " + mask.Message(err.Error())
	}
	return NewRpcError(msg, http.StatusBadRequest)
}

// UploadedFile represents a file uploaded via multipart/form-data.
//
// Files up to the in-memory threshold (App.UploadMemoryLimit, default
// DefaultUploadMemoryLimit = 8 MiB) are read into Data. Larger files are not loaded:
// Data is nil, Size holds the length, and the content stays in a temporary file that
// is removed when the request ends. Open, Bytes, SaveTo and Hash work for both kinds,
// so prefer them over reading Data directly.
type UploadedFile struct {
	Name  string `json:"name"`
	MIME  string `json:"mime"`
	Size  int64  `json:"size"`
	Data  []byte `json:"-"` // nil when the file was spooled to disk; use Open/Bytes/SaveTo
	Field string `json:"field,omitempty"`

	src uploadSource // spooled content (Data == nil); valid until the request ends
}

// uploadSource opens spooled upload content; *multipart.FileHeader implements it.
type uploadSource interface {
	Open() (multipart.File, error)
}

// errNoUploadContent is returned by Open/Bytes/SaveTo for files without content.
var errNoUploadContent = errors.New("lyn: uploaded file has no content")

// UploadRules configures validation constraints for UploadedFile.Validate.
type UploadRules struct {
	MaxBytes          int64
	AllowedMIMEs      []string
	AllowedExtensions []string
	Field             string
}

// FakeUploadedFile creates an in-memory UploadedFile for tests or programmatic uploads.
func FakeUploadedFile(name string, data []byte, mime string) *UploadedFile {
	cleanName := cleanUploadName(name)
	if strings.TrimSpace(mime) == "" {
		mime = "application/octet-stream"
	}
	buf := make([]byte, len(data))
	copy(buf, data)
	return &UploadedFile{
		Name: cleanName,
		MIME: mime,
		Size: int64(len(buf)),
		Data: buf,
	}
}

// UploadedFileFromHeader converts a multipart.FileHeader into an UploadedFile using
// DefaultUploadMemoryLimit: files up to 8 MiB are read into Data, larger ones keep
// reading from fh (Data == nil) and are valid until the owning multipart.Form's
// RemoveAll is called.
func UploadedFileFromHeader(field string, fh *multipart.FileHeader) (*UploadedFile, error) {
	if fh == nil {
		return nil, NewRpcError("Missing uploaded file", http.StatusBadRequest)
	}
	return newUploadedFile(field, fh.Filename, fh.Header.Get("Content-Type"), fh.Size, fh, DefaultUploadMemoryLimit)
}

// newUploadedFile builds an UploadedFile from src. Content of at most memLimit bytes
// is read into Data; anything larger (or everything, when memLimit < 0) is left in
// src and only its first 512 bytes are read, to sniff the MIME type.
func newUploadedFile(field, filename, declaredMIME string, size int64, src uploadSource, memLimit int64) (*UploadedFile, error) {
	f, err := src.Open()
	if err != nil {
		return nil, NewRpcError("Failed to open uploaded file", http.StatusBadRequest)
	}
	defer func() { _ = f.Close() }()

	uf := &UploadedFile{Name: cleanUploadName(filename), Field: field}
	if memLimit >= 0 && size <= memLimit {
		data := make([]byte, size)
		if _, err := io.ReadFull(f, data); err != nil {
			return nil, NewRpcError("Failed to read uploaded file", http.StatusBadRequest)
		}
		uf.Data, uf.Size = data, size
		uf.MIME = detectUploadMIME(declaredMIME, data)
		return uf, nil
	}
	head := make([]byte, 512)
	n, err := io.ReadFull(f, head)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil, NewRpcError("Failed to read uploaded file", http.StatusBadRequest)
	}
	uf.src, uf.Size = src, size
	uf.MIME = detectUploadMIME(declaredMIME, head[:n])
	return uf, nil
}

// maxUploadNameBytes caps sanitised upload file names (common filesystem limit).
const maxUploadNameBytes = 255

// cleanUploadName reduces a client-supplied file name to a safe base name: it keeps
// only the part after the last "/" or "\", drops control characters, strips leading
// dots/spaces (no hidden files or "..") and trailing dots/spaces, and falls back to
// "upload.bin" when nothing usable remains.
func cleanUploadName(name string) string {
	if i := strings.LastIndexAny(name, "/\\"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == utf8.RuneError {
			return -1
		}
		return r
	}, name)
	name = strings.TrimLeft(name, ". \t")
	name = strings.TrimRight(name, ". \t")
	if name == "" {
		return "upload.bin"
	}
	if len(name) > maxUploadNameBytes {
		ext := filepath.Ext(name)
		if len(ext) > 16 {
			ext = ""
		}
		stem := name[:maxUploadNameBytes-len(ext)]
		for !utf8.ValidString(stem) {
			stem = stem[:len(stem)-1]
		}
		name = stem + ext
	}
	return name
}

func detectUploadMIME(declared string, data []byte) string {
	base := strings.ToLower(strings.TrimSpace(strings.Split(declared, ";")[0]))
	sniffed := ""
	if len(data) > 0 {
		sniffed = strings.ToLower(strings.TrimSpace(strings.Split(http.DetectContentType(data), ";")[0]))
	}
	if base == "" || base == "application/octet-stream" {
		if sniffed != "" {
			return sniffed
		}
		return "application/octet-stream"
	}
	if sniffed != "" && sniffed != "application/octet-stream" && sniffed != "text/plain" {
		return sniffed
	}
	if sniffed == "text/plain" && claimsBinaryMedia(base) {
		// Text content declared as an image/audio/video/PDF: trust the bytes, not the client.
		return sniffed
	}
	return base
}

// claimsBinaryMedia reports whether a declared MIME type names a binary format that
// http.DetectContentType recognises (so a "text/plain" sniff contradicts it).
func claimsBinaryMedia(m string) bool {
	return strings.HasPrefix(m, "image/") || strings.HasPrefix(m, "audio/") ||
		strings.HasPrefix(m, "video/") || m == "application/pdf"
}

// storedExtensions maps sniffed MIME types to the extension StoredExtension returns.
var storedExtensions = map[string]string{
	"image/png": "png", "image/jpeg": "jpg", "image/gif": "gif", "image/webp": "webp",
	"image/bmp": "bmp", "image/x-icon": "ico", "image/avif": "avif",
	"application/pdf": "pdf", "application/zip": "zip", "application/x-gzip": "gz",
	"application/wasm": "wasm", "application/ogg": "ogg",
	"audio/mpeg": "mp3", "audio/wave": "wav", "audio/aiff": "aiff", "audio/basic": "au",
	"audio/midi": "mid", "video/mp4": "mp4", "video/webm": "webm", "video/avi": "avi",
	"font/woff": "woff", "font/woff2": "woff2", "font/ttf": "ttf", "font/otf": "otf",
	"text/plain": "txt", "text/csv": "csv", "application/json": "json",
}

// StoredExtension returns a safe extension (without dot) for storing the file, derived from
// its server-side MIME type through a fixed allow-list, never from the client file name:
// "png" for a PNG named "x.html", and "bin" for anything not on the list (HTML, SVG, scripts).
// Use it, with a generated base name, when choosing a storage key for an upload.
func (f *UploadedFile) StoredExtension() string {
	if f == nil {
		return "bin"
	}
	m := strings.ToLower(strings.TrimSpace(strings.Split(f.MIME, ";")[0]))
	if ext, ok := storedExtensions[m]; ok {
		return ext
	}
	return "bin"
}

// IsValid reports whether the uploaded file has a name, content (in memory or
// spooled to disk) and a non-negative size.
func (f *UploadedFile) IsValid() bool {
	return f != nil && f.Name != "" && (f.Data != nil || f.src != nil) && f.Size >= 0
}

// Extension returns the lowercased extension of the client-supplied name without a leading
// dot (e.g. "png"). It is attacker-controlled: use StoredExtension to name stored files.
func (f *UploadedFile) Extension() string {
	if f == nil {
		return ""
	}
	ext := filepath.Ext(f.Name)
	return strings.ToLower(strings.TrimPrefix(ext, "."))
}

// memUploadFile adapts in-memory upload bytes to multipart.File.
type memUploadFile struct{ *io.SectionReader }

func (memUploadFile) Close() error { return nil }

// Open returns a reader over the file's content, wherever it lives (Data or a
// temporary file). The caller must Close it. Spooled files can only be opened until
// the request that uploaded them ends.
func (f *UploadedFile) Open() (multipart.File, error) {
	switch {
	case f == nil:
		return nil, errNoUploadContent
	case f.Data != nil:
		return memUploadFile{io.NewSectionReader(bytes.NewReader(f.Data), 0, int64(len(f.Data)))}, nil
	case f.src != nil:
		return f.src.Open()
	}
	return nil, errNoUploadContent
}

// Bytes returns the file's content: Data itself for in-memory files (do not modify
// it), or a fresh copy read from the temporary file for spooled ones. Reading a large
// spooled file loads it into memory; prefer Open or SaveTo for those.
func (f *UploadedFile) Bytes() ([]byte, error) {
	if f != nil && f.Data != nil {
		return f.Data, nil
	}
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	data := make([]byte, f.Size)
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, err
	}
	return data, nil
}

// SaveTo copies the file's content to path (created or truncated with mode 0644,
// parent directories created as needed) without loading a spooled file into memory.
// A partially written file is removed on error.
func (f *UploadedFile) SaveTo(path string) error {
	r, err := f.Open()
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	w, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, r)
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

// Contents returns the raw file bytes. For a spooled file (Data == nil) it reads the
// whole temporary file into memory and returns nil if that fails; prefer Bytes (which
// reports the error), Open or SaveTo.
func (f *UploadedFile) Contents() []byte {
	data, _ := f.Bytes()
	return data
}

// Hash returns the lowercase SHA-256 hex digest of the file's contents, streaming
// spooled files. It returns "" if a spooled file can no longer be read.
func (f *UploadedFile) Hash() string {
	if f == nil {
		return ""
	}
	if f.Data != nil || f.src == nil {
		sum := sha256.Sum256(f.Data)
		return hex.EncodeToString(sum[:])
	}
	r, err := f.src.Open()
	if err != nil {
		return ""
	}
	defer func() { _ = r.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Validate checks upload integrity, size limit, MIME types (exact or wildcard `type/*`),
// and case-insensitive file extensions (without leading dot).
// Returns an HTTP 422 *RpcError with `Data: map[string]any{"errors": map[string][]string{field: ...}}` on failure.
func (f *UploadedFile) Validate(rules UploadRules) error {
	field := rules.Field
	if field == "" && f != nil && f.Field != "" {
		field = f.Field
	}
	if field == "" {
		field = "file"
	}
	fail := func(msg string) error {
		return NewRpcError(msg, http.StatusUnprocessableEntity, map[string]any{
			"errors": map[string][]string{field: {msg}},
		})
	}

	if !f.IsValid() {
		return fail("The uploaded file is invalid or incomplete.")
	}
	if rules.MaxBytes > 0 && f.Size > rules.MaxBytes {
		mb := float64(rules.MaxBytes) / 1048576.0
		return fail(fmt.Sprintf("File exceeds maximum allowed size of %.2f MB.", mb))
	}
	if len(rules.AllowedMIMEs) > 0 {
		actual := strings.ToLower(strings.TrimSpace(strings.Split(f.MIME, ";")[0]))
		matched := false
		for _, pattern := range rules.AllowedMIMEs {
			p := strings.ToLower(strings.TrimSpace(pattern))
			if p == actual || p == "*/*" {
				matched = true
				break
			}
			if strings.HasSuffix(p, "/*") {
				prefix := strings.TrimSuffix(p, "*")
				if strings.HasPrefix(actual, prefix) {
					matched = true
					break
				}
			}
		}
		if !matched {
			return fail(fmt.Sprintf("Unsupported file type '%s'.", f.MIME))
		}
	}
	if len(rules.AllowedExtensions) > 0 {
		ext := f.Extension()
		matched := false
		for _, allowed := range rules.AllowedExtensions {
			norm := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(allowed), "."))
			if ext != "" && ext == norm {
				matched = true
				break
			}
		}
		if !matched {
			return fail(fmt.Sprintf("File extension '.%s' is not allowed.", ext))
		}
	}
	return nil
}

type uploadCtxKey struct{}

// WithUploadedFiles attaches parsed multipart uploaded files (field -> files) to ctx.
func WithUploadedFiles(ctx context.Context, files map[string][]*UploadedFile) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, uploadCtxKey{}, files)
}

// UploadedFilesFromContext returns all uploaded files attached to ctx for field.
func UploadedFilesFromContext(ctx context.Context, field string) []*UploadedFile {
	if ctx == nil {
		return nil
	}
	var files map[string][]*UploadedFile
	switch v := ctx.Value(uploadCtxKey{}).(type) {
	case map[string][]*UploadedFile:
		files = v
	case *lazyUploads:
		files = v.get()
	}
	if len(files) == 0 {
		return nil
	}
	return files[field]
}

// UploadedFileFromContext returns the first uploaded file attached to ctx for field.
func UploadedFileFromContext(ctx context.Context, field string) (*UploadedFile, bool) {
	list := UploadedFilesFromContext(ctx, field)
	if len(list) == 0 {
		return nil, false
	}
	return list[0], true
}

// FormValueFromContext reads a multipart/form-data text field from the active request bound to ctx,
// ensuring lazy multipart parsing has completed first.
func FormValueFromContext(ctx context.Context, field string) (string, bool) {
	if ctx == nil {
		return "", false
	}
	if l, ok := ctx.Value(uploadCtxKey{}).(*lazyUploads); ok && l != nil {
		_ = l.get()
	}
	r := Request(ctx)
	if r == nil {
		return "", false
	}
	if r.MultipartForm != nil {
		if vals, ok := r.MultipartForm.Value[field]; ok && len(vals) > 0 {
			return vals[0], true
		}
	}
	if r.Form != nil {
		if vals, ok := r.Form[field]; ok && len(vals) > 0 {
			return vals[0], true
		}
	}
	return "", false
}
