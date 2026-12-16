package lyn_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"strings"
	"testing"

	"github.com/lyn-framework/lyn-go/lyn"
)

func TestUploadedFileMethodsAndValidation(t *testing.T) {
	// FakeUploadedFile defaults, basename sanitization, nil data
	f := lyn.FakeUploadedFile("../../nested/Photo.PNG", []byte("hello-world"), "")
	if !f.IsValid() {
		t.Fatal("expected FakeUploadedFile to be valid")
	}
	if f.Name != "Photo.PNG" {
		t.Fatalf("expected sanitized basename Photo.PNG, got %q", f.Name)
	}
	if f.MIME != "application/octet-stream" {
		t.Fatalf("expected default MIME application/octet-stream, got %q", f.MIME)
	}
	if f.Size != 11 || string(f.Contents()) != "hello-world" {
		t.Fatalf("unexpected size/contents: %d %q", f.Size, string(f.Contents()))
	}
	if f.Extension() != "png" {
		t.Fatalf("expected extension png, got %q", f.Extension())
	}
	wantSum := sha256.Sum256([]byte("hello-world"))
	if f.Hash() != hex.EncodeToString(wantSum[:]) {
		t.Fatalf("hash mismatch: got %q", f.Hash())
	}

	// Empty name and "." name fall back to "upload.bin"
	if fEmpty := lyn.FakeUploadedFile("", nil, "text/plain"); fEmpty.Name != "upload.bin" || !fEmpty.IsValid() {
		t.Fatalf("empty name fake upload failed: %+v", fEmpty)
	}
	if fDot := lyn.FakeUploadedFile(".", []byte("x"), "text/plain"); fDot.Name != "upload.bin" {
		t.Fatalf("dot name fake upload failed: %+v", fDot)
	}
	if fSlash := lyn.FakeUploadedFile("/", []byte("x"), "text/plain"); fSlash.Name != "upload.bin" {
		t.Fatalf("slash name fake upload failed: %+v", fSlash)
	}

	// Nil receiver edge cases
	var nilFile *lyn.UploadedFile
	if nilFile.IsValid() || nilFile.Extension() != "" || nilFile.Contents() != nil || nilFile.Hash() != "" {
		t.Fatal("nil UploadedFile methods should return zero values")
	}
	if err := nilFile.Validate(lyn.UploadRules{}); err == nil {
		t.Fatal("expected Validate on nil file to fail")
	}

	// Invalid struct (missing Data)
	invalid := &lyn.UploadedFile{Name: "bad.txt", Data: nil, Size: 0, Field: "doc"}
	err := invalid.Validate(lyn.UploadRules{})
	var rpcErr *lyn.RpcError
	if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 RpcError for invalid file, got %v", err)
	}
	dataMap, _ := rpcErr.Data.(map[string]any)
	errMap, _ := dataMap["errors"].(map[string][]string)
	if len(errMap["doc"]) == 0 {
		t.Fatalf("expected error keyed under field 'doc', got %+v", rpcErr.Data)
	}

	// Valid image file with exact MIME, wildcard MIME, */*, and case-insensitive extensions
	img := lyn.FakeUploadedFile("avatar.JPG", make([]byte, 512), "image/jpeg; charset=binary")
	if err := img.Validate(lyn.UploadRules{
		MaxBytes:          1024,
		AllowedMIMEs:      []string{"image/png", "image/*"},
		AllowedExtensions: []string{".png", "jpg"},
		Field:             "avatar",
	}); err != nil {
		t.Fatalf("expected valid image upload to pass, got %v", err)
	}
	if err := img.Validate(lyn.UploadRules{
		AllowedMIMEs: []string{"*/*"},
	}); err != nil {
		t.Fatalf("expected */* wildcard to pass, got %v", err)
	}
	if err := img.Validate(lyn.UploadRules{
		AllowedMIMEs: []string{"image/jpeg"},
	}); err != nil {
		t.Fatalf("expected exact MIME match to pass, got %v", err)
	}

	// Size limit failure
	err = img.Validate(lyn.UploadRules{MaxBytes: 100, Field: "avatar"})
	if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusUnprocessableEntity || !strings.Contains(rpcErr.Message, "maximum allowed size") {
		t.Fatalf("expected 422 max size error, got %v", err)
	}

	// MIME mismatch failure
	err = img.Validate(lyn.UploadRules{AllowedMIMEs: []string{"application/pdf", "text/*"}})
	if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusUnprocessableEntity || !strings.Contains(rpcErr.Message, "Unsupported file type") {
		t.Fatalf("expected 422 MIME error, got %v", err)
	}

	// Extension mismatch failure (and no-extension file)
	err = img.Validate(lyn.UploadRules{AllowedExtensions: []string{"png", "webp"}})
	if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusUnprocessableEntity || !strings.Contains(rpcErr.Message, "not allowed") {
		t.Fatalf("expected 422 extension error, got %v", err)
	}
	noExt := lyn.FakeUploadedFile("README", []byte("hi"), "text/plain")
	if err := noExt.Validate(lyn.UploadRules{AllowedExtensions: []string{"txt"}}); err == nil {
		t.Fatal("expected extension failure for extensionless file")
	}
}

func TestUploadedFileFromHeaderAndContextHelpers(t *testing.T) {
	// Nil header
	if _, err := lyn.UploadedFileFromHeader("f", nil); err == nil {
		t.Fatal("expected error for nil FileHeader")
	}
	// Empty FileHeader whose Open() fails
	if _, err := lyn.UploadedFileFromHeader("f", &multipart.FileHeader{Filename: "broken.txt"}); err == nil {
		t.Fatal("expected Open() error for uninitialized FileHeader")
	}

	// Build real multipart form with:
	// 1. PNG bytes declared as application/octet-stream (sniffs to image/png)
	// 2. JSON bytes declared as application/json (preserves application/json over text/plain)
	// 3. PNG bytes spoofing text/plain (sniffs to image/png)
	// 4. Empty file with no Content-Type (defaults to application/octet-stream)
	pngMagic := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0x0d, 'I', 'H', 'D', 'R'}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)

	addPart := func(field, filename, ct string, data []byte) {
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", `form-data; name="`+field+`"; filename="`+filename+`"`)
		if ct != "" {
			h.Set("Content-Type", ct)
		}
		p, err := mw.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = p.Write(data)
	}
	addPart("img", "pic.png", "application/octet-stream", pngMagic)
	addPart("cfg", "data.json", "application/json", []byte(`{"ok":true}`))
	addPart("spoof", "fake.txt", "text/plain", pngMagic)
	addPart("empty", "zero.bin", "", nil)
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/upload", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if err := req.ParseMultipartForm(lyn.DefaultMaxUploadMemory); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = req.MultipartForm.RemoveAll() }()

	uImg, err := lyn.UploadedFileFromHeader("img", req.MultipartForm.File["img"][0])
	if err != nil || uImg.MIME != "image/png" || uImg.Field != "img" {
		t.Fatalf("img sniff failed: %+v err=%v", uImg, err)
	}
	uCfg, err := lyn.UploadedFileFromHeader("cfg", req.MultipartForm.File["cfg"][0])
	if err != nil || uCfg.MIME != "application/json" {
		t.Fatalf("cfg MIME preservation failed: %+v err=%v", uCfg, err)
	}
	uSpoof, err := lyn.UploadedFileFromHeader("spoof", req.MultipartForm.File["spoof"][0])
	if err != nil || uSpoof.MIME != "image/png" {
		t.Fatalf("spoof binary sniff failed: %+v err=%v", uSpoof, err)
	}
	uEmpty, err := lyn.UploadedFileFromHeader("empty", req.MultipartForm.File["empty"][0])
	if err != nil || uEmpty.MIME != "application/octet-stream" || uEmpty.Size != 0 || !uEmpty.IsValid() {
		t.Fatalf("empty file failed: %+v err=%v", uEmpty, err)
	}

	// Context helpers
	if got, ok := lyn.UploadedFileFromContext(nil, "img"); ok || got != nil {
		t.Fatal("nil ctx should return nil, false")
	}
	if list := lyn.UploadedFilesFromContext(nil, "img"); list != nil {
		t.Fatal("nil ctx should return nil slice")
	}
	emptyCtx := lyn.WithUploadedFiles(context.Background(), map[string][]*lyn.UploadedFile{})
	if list := lyn.UploadedFilesFromContext(emptyCtx, "img"); list != nil {
		t.Fatal("empty files map should return nil")
	}

	ctx := lyn.WithUploadedFiles(nil, map[string][]*lyn.UploadedFile{
		"docs": {uImg, uCfg},
	})
	if first, ok := lyn.UploadedFileFromContext(ctx, "docs"); !ok || first != uImg {
		t.Fatalf("UploadedFileFromContext mismatch: %+v ok=%v", first, ok)
	}
	if all := lyn.UploadedFilesFromContext(ctx, "docs"); len(all) != 2 {
		t.Fatalf("UploadedFilesFromContext len = %d, want 2", len(all))
	}
	if _, ok := lyn.UploadedFileFromContext(ctx, "missing"); ok {
		t.Fatal("missing field should return ok=false")
	}
}

func TestServeEndpointBodyRestoreAndMultipartUpload(t *testing.T) {
	// F1-06: JSON body restored on r.Body so lyn.Request(ctx).Body can be decoded again
	var decodedFromReq struct {
		Name string `json:"name"`
	}
	jsonEP := &lyn.EndpointRoute{
		Name:   "api.Create",
		Method: http.MethodPost,
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, body []byte) (any, error) {
			req := lyn.Request(ctx)
			if req == nil {
				return nil, errors.New("missing request in ctx")
			}
			b2, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			if string(b2) != string(body) {
				return nil, errors.New("restored body mismatch")
			}
			if err := json.Unmarshal(b2, &decodedFromReq); err != nil {
				return nil, err
			}
			return map[string]any{"name": decodedFromReq.Name}, nil
		},
	}

	// Direct ServeEndpoint call (no App.dispatch wrapper)
	req := httptest.NewRequest(http.MethodPost, "/api/create", strings.NewReader(`{"name":"Ada"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	lyn.ServeEndpoint(rec, req, jsonEP, nil, nil, true)
	if rec.Code != http.StatusOK || decodedFromReq.Name != "Ada" {
		t.Fatalf("F1-06 direct ServeEndpoint failed: %d %s", rec.Code, rec.Body.String())
	}

	// Through App.ServeHTTP (with WithHTTP already attached)
	rt := lyn.NewRouteTable()
	rt.RegisterEndpoint(lyn.EndpointRoute{
		Name:    "api.Create",
		Method:  http.MethodPost,
		Pattern: "/api/create",
		Handle:  jsonEP.Handle,
	})
	app := &lyn.App{
		Routes:     rt,
		Server:     lyn.NewServerRegistry(),
		Components: lyn.NewComponentRegistry(),
		Contexts:   lyn.NewContextRegistry(),
	}
	req2 := httptest.NewRequest(http.MethodPost, "/api/create", strings.NewReader(`{"name":"Grace"}`))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	app.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), `"Grace"`) {
		t.Fatalf("F1-06 App.ServeHTTP failed: %d %s", rec2.Code, rec2.Body.String())
	}

	// Multipart upload through ServeEndpoint
	uploadEP := &lyn.EndpointRoute{
		Name:   "api.Upload",
		Method: http.MethodPost,
		Handle: func(ctx context.Context, _ map[string]string, _ url.Values, _ []byte) (any, error) {
			f, ok := lyn.UploadedFileFromContext(ctx, "file")
			if !ok {
				return nil, lyn.NewRpcError("no file", http.StatusBadRequest)
			}
			if err := f.Validate(lyn.UploadRules{MaxBytes: 1024, AllowedExtensions: []string{"txt"}}); err != nil {
				return nil, err
			}
			return map[string]any{
				"name": f.Name,
				"size": f.Size,
				"text": string(f.Contents()),
			}, nil
		},
	}

	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, _ := mw.CreateFormFile("file", "notes.txt")
	_, _ = fw.Write([]byte("uploaded content"))
	_ = mw.Close()

	mpReq := httptest.NewRequest(http.MethodPost, "/api/upload", &mpBuf)
	mpReq.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	lyn.ServeEndpoint(rec, mpReq, uploadEP, nil, nil, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"uploaded content"`) {
		t.Fatalf("multipart ServeEndpoint failed: %d %s", rec.Code, rec.Body.String())
	}

	// Malformed multipart body -> 400
	badMP := httptest.NewRequest(http.MethodPost, "/api/upload", strings.NewReader("not-multipart"))
	badMP.Header.Set("Content-Type", "multipart/form-data; boundary=abc")
	rec = httptest.NewRecorder()
	lyn.ServeEndpoint(rec, badMP, uploadEP, nil, nil, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed multipart expected 400, got %d %s", rec.Code, rec.Body.String())
	}
}
