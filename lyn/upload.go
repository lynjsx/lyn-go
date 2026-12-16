package lyn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"
)

// DefaultMaxUploadMemory is the legacy multipart form memory limit (32 MiB).
// Endpoint uploads now keep at most maxUploadMemory (8 MiB) of file parts in memory
// while parsing and spill the rest to temporary files.
const DefaultMaxUploadMemory int64 = 32 << 20

// DefaultMaxUploadBytes is the default cap on a whole multipart/form-data endpoint
// request body (32 MiB). Override with App.MaxUploadBytes / EndpointOptions.MaxUploadBytes.
const DefaultMaxUploadBytes int64 = 32 << 20

// maxUploadMemory caps how much of a multipart body ParseMultipartForm keeps in RAM.
const maxUploadMemory int64 = 8 << 20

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
// into UploadedFiles keyed by form field.
func parseUploads(r *http.Request, limit int64) (map[string][]*UploadedFile, error) {
	mem := maxUploadMemory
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
				uf, err := UploadedFileFromHeader(field, fh)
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
		msg += ": " + err.Error()
	}
	return NewRpcError(msg, http.StatusBadRequest)
}

// UploadedFile represents a file uploaded via multipart/form-data.
type UploadedFile struct {
	Name  string `json:"name"`
	MIME  string `json:"mime"`
	Size  int64  `json:"size"`
	Data  []byte `json:"-"`
	Field string `json:"field,omitempty"`
}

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

// UploadedFileFromHeader reads a multipart.FileHeader into an in-memory UploadedFile.
func UploadedFileFromHeader(field string, fh *multipart.FileHeader) (*UploadedFile, error) {
	if fh == nil {
		return nil, NewRpcError("Missing uploaded file", http.StatusBadRequest)
	}
	f, err := fh.Open()
	if err != nil {
		return nil, NewRpcError("Failed to open uploaded file", http.StatusBadRequest)
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(f)
	if err != nil {
		return nil, NewRpcError("Failed to read uploaded file", http.StatusBadRequest)
	}
	if data == nil {
		data = []byte{}
	}
	return &UploadedFile{
		Name:  cleanUploadName(fh.Filename),
		MIME:  detectUploadMIME(fh.Header.Get("Content-Type"), data),
		Size:  int64(len(data)),
		Data:  data,
		Field: field,
	}, nil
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
	return base
}

// IsValid reports whether the uploaded file has valid name, data, and non-negative size.
func (f *UploadedFile) IsValid() bool {
	return f != nil && f.Name != "" && f.Data != nil && f.Size >= 0
}

// Extension returns the lowercased file extension without a leading dot (e.g. "png").
func (f *UploadedFile) Extension() string {
	if f == nil {
		return ""
	}
	ext := filepath.Ext(f.Name)
	return strings.ToLower(strings.TrimPrefix(ext, "."))
}

// Contents returns the raw file bytes.
func (f *UploadedFile) Contents() []byte {
	if f == nil {
		return nil
	}
	return f.Data
}

// Hash returns the lowercase SHA-256 hex digest of the file's contents.
func (f *UploadedFile) Hash() string {
	if f == nil {
		return ""
	}
	sum := sha256.Sum256(f.Data)
	return hex.EncodeToString(sum[:])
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
