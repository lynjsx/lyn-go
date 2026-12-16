package storage_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/src/storage"
)

func TestLocalDiskFullOperationsAndErrors(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	disk := storage.NewLocalDisk(root, "/storage/")

	// Put & Get
	if err := disk.Put(ctx, "avatars/ada.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	b, err := disk.Get(ctx, "/avatars/ada.txt")
	if err != nil || string(b) != "hello" {
		t.Fatalf("unexpected read: %q %v", string(b), err)
	}

	// Exists (true, false, directory returns false)
	ok, err := disk.Exists(ctx, "avatars/ada.txt")
	if err != nil || !ok {
		t.Fatalf("expected exists=true, got %v %v", ok, err)
	}
	ok, err = disk.Exists(ctx, "avatars/missing.txt")
	if err != nil || ok {
		t.Fatalf("expected exists=false, got %v %v", ok, err)
	}
	ok, err = disk.Exists(ctx, "avatars")
	if err != nil || ok {
		t.Fatalf("expected dir exists=false, got %v %v", ok, err)
	}

	// Size
	sz, err := disk.Size(ctx, "avatars/ada.txt")
	if err != nil || sz != 5 {
		t.Fatalf("expected size=5, got %d %v", sz, err)
	}
	if _, err := disk.Size(ctx, "avatars/missing.txt"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing Size, got %v", err)
	}

	// Get missing -> ErrNotFound
	if _, err := disk.Get(ctx, "avatars/missing.txt"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	// Copy & Move
	if err := disk.Copy(ctx, "avatars/ada.txt", "backups/ada-copy.txt"); err != nil {
		t.Fatal(err)
	}
	if err := disk.Copy(ctx, "avatars/nope.txt", "backups/x.txt"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("expected ErrNotFound on Copy missing src, got %v", err)
	}
	if err := disk.Move(ctx, "backups/ada-copy.txt", "archive/ada-moved.txt"); err != nil {
		t.Fatal(err)
	}
	if err := disk.Move(ctx, "backups/nope.txt", "archive/x.txt"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("expected ErrNotFound on Move missing src, got %v", err)
	}
	if exists, _ := disk.Exists(ctx, "backups/ada-copy.txt"); exists {
		t.Fatal("expected source deleted after Move")
	}

	// List (all & filtered prefix, including backslash normalization)
	all, err := disk.List(ctx, "")
	if err != nil || !reflect.DeepEqual(all, []string{"archive/ada-moved.txt", "avatars/ada.txt"}) {
		t.Fatalf("unexpected List all: %v %v", all, err)
	}
	filtered, err := disk.List(ctx, `avatars\`)
	if err != nil || !reflect.DeepEqual(filtered, []string{"avatars/ada.txt"}) {
		t.Fatalf("unexpected List filtered: %v %v", filtered, err)
	}

	// List on non-existent root directory handles WalkDir error cleanly
	missingRootDisk := storage.NewLocalDisk(filepath.Join(root, "does-not-exist"), "/storage")
	emptyList, err := missingRootDisk.List(ctx, "")
	if err != nil || len(emptyList) != 0 {
		t.Fatalf("expected empty list for non-existent root, got %v %v", emptyList, err)
	}

	// URL (valid & invalid)
	if u := disk.URL("/avatars/ada.txt"); u != "/storage/avatars/ada.txt" {
		t.Fatalf("unexpected URL: %q", u)
	}
	if u := disk.URL("../bad"); u != "" {
		t.Fatalf("expected empty URL for invalid key, got %q", u)
	}

	// Delete (existing & missing)
	if err := disk.Delete(ctx, "archive/ada-moved.txt"); err != nil {
		t.Fatal(err)
	}
	if err := disk.Delete(ctx, "archive/does-not-exist.txt"); err != nil {
		t.Fatalf("deleting missing file should succeed, got %v", err)
	}

	// Path traversal errors on every method
	for _, bad := range []string{"../../etc/passwd", ".", "", "/", `..\secret`} {
		if err := disk.Put(ctx, bad, []byte("x")); !errors.Is(err, storage.ErrInvalidPath) {
			t.Fatalf("Put(%q) expected ErrInvalidPath, got %v", bad, err)
		}
		if _, err := disk.Get(ctx, bad); !errors.Is(err, storage.ErrInvalidPath) {
			t.Fatalf("Get(%q) expected ErrInvalidPath, got %v", bad, err)
		}
		if _, err := disk.Exists(ctx, bad); !errors.Is(err, storage.ErrInvalidPath) {
			t.Fatalf("Exists(%q) expected ErrInvalidPath, got %v", bad, err)
		}
		if err := disk.Delete(ctx, bad); !errors.Is(err, storage.ErrInvalidPath) {
			t.Fatalf("Delete(%q) expected ErrInvalidPath, got %v", bad, err)
		}
		if _, err := disk.Size(ctx, bad); !errors.Is(err, storage.ErrInvalidPath) {
			t.Fatalf("Size(%q) expected ErrInvalidPath, got %v", bad, err)
		}
	}

	// Filesystem error branches: parent path is a regular file (ENOTDIR) & non-empty dir
	if err := disk.Put(ctx, "regularfile", []byte("data")); err != nil {
		t.Fatal(err)
	}
	if err := disk.Put(ctx, "regularfile/child.txt", []byte("x")); err == nil {
		t.Fatal("expected MkdirAll error when parent is a regular file")
	}
	if _, err := disk.Exists(ctx, "regularfile/child.txt"); err == nil {
		t.Fatal("expected non-IsNotExist stat error on Exists under regular file")
	}
	if _, err := disk.Size(ctx, "regularfile/child.txt"); err == nil {
		t.Fatal("expected non-IsNotExist stat error on Size under regular file")
	}
	// Reading a directory hits non-IsNotExist ReadFile error
	if _, err := disk.Get(ctx, "avatars"); err == nil || errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("expected EISDIR error reading dir, got %v", err)
	}
	// Deleting a non-empty directory returns error
	if err := disk.Delete(ctx, "avatars"); err == nil {
		t.Fatal("expected error deleting non-empty directory")
	}

	// Root "/" edge case triggers prefix containment guard in resolve
	rootSlash := storage.NewLocalDisk(string(os.PathSeparator), "/storage")
	if _, err := rootSlash.Get(ctx, "a"); !errors.Is(err, storage.ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath for root=/, got %v", err)
	}
}

func TestMemoryDiskRegistryAndFake(t *testing.T) {
	ctx := context.Background()
	origDefault := storage.Default()
	t.Cleanup(func() { storage.RegisterDisk("default", origDefault) })

	// Fake default & named
	md := storage.Fake()
	if storage.Default() != md {
		t.Fatal("expected Fake() to install default disk")
	}
	named := storage.Fake("uploads")
	if storage.DiskByName("uploads") != named {
		t.Fatal("expected DiskByName(uploads) to return named disk")
	}
	if storage.DiskByName("nonexistent") != md {
		t.Fatal("expected unknown disk name to fall back to default")
	}

	// RegisterDisk custom
	custom := storage.NewMemoryDisk("/cdn/")
	storage.RegisterDisk("cdn", custom)
	if storage.DiskByName("cdn") != custom {
		t.Fatal("expected DiskByName(cdn) to return custom disk")
	}

	// MemoryDisk full CRUD + immutability + errors
	orig := []byte("hello-mem")
	if err := md.Put(ctx, "docs/a.txt", orig); err != nil {
		t.Fatal(err)
	}
	orig[0] = 'X' // mutate caller slice; stored copy must be unaffected
	got, err := md.Get(ctx, "docs/a.txt")
	if err != nil || string(got) != "hello-mem" {
		t.Fatalf("unexpected MemoryDisk Get: %q %v", string(got), err)
	}
	got[0] = 'Y' // mutate returned slice; stored copy must remain unaffected
	got2, _ := md.Get(ctx, "docs/a.txt")
	if string(got2) != "hello-mem" {
		t.Fatalf("expected immutable copy, got %q", string(got2))
	}

	if ok, err := md.Exists(ctx, "docs/a.txt"); err != nil || !ok {
		t.Fatalf("expected exists=true, got %v %v", ok, err)
	}
	if ok, err := md.Exists(ctx, "docs/missing.txt"); err != nil || ok {
		t.Fatalf("expected exists=false, got %v %v", ok, err)
	}
	if sz, err := md.Size(ctx, "docs/a.txt"); err != nil || sz != 9 {
		t.Fatalf("expected size=9, got %d %v", sz, err)
	}
	if _, err := md.Size(ctx, "docs/missing.txt"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if _, err := md.Get(ctx, "docs/missing.txt"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	if err := md.Copy(ctx, "docs/a.txt", "docs/b.txt"); err != nil {
		t.Fatal(err)
	}
	if err := md.Copy(ctx, "docs/nope.txt", "docs/c.txt"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("expected ErrNotFound on Copy, got %v", err)
	}
	if err := md.Move(ctx, "docs/b.txt", "other/c.txt"); err != nil {
		t.Fatal(err)
	}
	if err := md.Move(ctx, "docs/nope.txt", "other/d.txt"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("expected ErrNotFound on Move, got %v", err)
	}

	listAll, err := md.List(ctx, "")
	if err != nil || !reflect.DeepEqual(listAll, []string{"docs/a.txt", "other/c.txt"}) {
		t.Fatalf("unexpected List all: %v %v", listAll, err)
	}
	listPref, err := md.List(ctx, "/docs/")
	if err != nil || !reflect.DeepEqual(listPref, []string{"docs/a.txt"}) {
		t.Fatalf("unexpected List prefix: %v %v", listPref, err)
	}

	if u := md.URL("docs/a.txt"); u != "/storage/docs/a.txt" {
		t.Fatalf("unexpected URL: %q", u)
	}
	if u := md.URL("../bad"); u != "" {
		t.Fatalf("expected empty URL for bad key, got %q", u)
	}

	if err := md.Delete(ctx, "docs/a.txt"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := md.Exists(ctx, "docs/a.txt"); ok {
		t.Fatal("expected deleted key not to exist")
	}

	// Invalid paths on MemoryDisk
	for _, bad := range []string{"../escape", "", "."} {
		if err := md.Put(ctx, bad, []byte("x")); !errors.Is(err, storage.ErrInvalidPath) {
			t.Fatalf("MemoryDisk.Put(%q) = %v", bad, err)
		}
		if _, err := md.Get(ctx, bad); !errors.Is(err, storage.ErrInvalidPath) {
			t.Fatalf("MemoryDisk.Get(%q) = %v", bad, err)
		}
		if _, err := md.Exists(ctx, bad); !errors.Is(err, storage.ErrInvalidPath) {
			t.Fatalf("MemoryDisk.Exists(%q) = %v", bad, err)
		}
		if err := md.Delete(ctx, bad); !errors.Is(err, storage.ErrInvalidPath) {
			t.Fatalf("MemoryDisk.Delete(%q) = %v", bad, err)
		}
		if _, err := md.Size(ctx, bad); !errors.Is(err, storage.ErrInvalidPath) {
			t.Fatalf("MemoryDisk.Size(%q) = %v", bad, err)
		}
	}
}

func TestSignedURLsAndSigningKey(t *testing.T) {
	storage.SetSigningKey([]byte("super-secret-test-key"))

	signed := storage.SignedURL("https://app.test/files/", "/avatars/ada.txt", time.Minute)
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatal(err)
	}
	if !storage.VerifySignedURL("avatars/ada.txt", u.Query()) {
		t.Fatal("expected valid signed URL")
	}
	if storage.VerifySignedURL("avatars/other.txt", u.Query()) {
		t.Fatal("expected mismatched key to fail")
	}

	// Tampered signature
	tampered := u.Query()
	tampered.Set("signature", "deadbeef")
	if storage.VerifySignedURL("avatars/ada.txt", tampered) {
		t.Fatal("expected tampered signature to fail")
	}

	// Missing expires or signature
	if storage.VerifySignedURL("avatars/ada.txt", url.Values{"expires": {"9999999999"}}) {
		t.Fatal("expected missing signature to fail")
	}
	if storage.VerifySignedURL("avatars/ada.txt", url.Values{"signature": {"abc"}}) {
		t.Fatal("expected missing expires to fail")
	}

	// Non-numeric expires
	if storage.VerifySignedURL("avatars/ada.txt", url.Values{"expires": {"notanint"}, "signature": {"abc"}}) {
		t.Fatal("expected non-numeric expires to fail")
	}

	// Expired URL
	expiredURL := storage.SignedURL("https://app.test/files", "avatars/ada.txt", -5*time.Second)
	eu, _ := url.Parse(expiredURL)
	if storage.VerifySignedURL("avatars/ada.txt", eu.Query()) {
		t.Fatal("expected expired URL to fail verification")
	}

	// Changing signing key invalidates previously issued URLs
	storage.SetSigningKey([]byte("rotated-secret-key"))
	if storage.VerifySignedURL("avatars/ada.txt", u.Query()) {
		t.Fatal("expected URL signed with old key to fail after key rotation")
	}
}

func TestS3SigV4DiskComprehensive(t *testing.T) {
	var mu sync.Mutex
	objs := map[string][]byte{}
	var lastAuth, lastAmzDate, lastContentSHA string
	forceStatus := 0
	badXML := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		lastAuth = r.Header.Get("Authorization")
		lastAmzDate = r.Header.Get("X-Amz-Date")
		lastContentSHA = r.Header.Get("X-Amz-Content-Sha256")
		if forceStatus != 0 {
			w.WriteHeader(forceStatus)
			_, _ = w.Write([]byte("forced error"))
			return
		}
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			objs[r.URL.Path] = b
			w.WriteHeader(http.StatusOK)
		case http.MethodHead:
			b, ok := objs[r.URL.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(b)))
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			if r.URL.Query().Get("list-type") == "2" {
				w.Header().Set("Content-Type", "application/xml")
				if badXML {
					_, _ = w.Write([]byte(`<ListBucketResult><unclosed>`))
					return
				}
				pref := r.URL.Query().Get("prefix")
				var sb strings.Builder
				sb.WriteString(`<ListBucketResult>`)
				for fullPath := range objs {
					// Strip "/mybucket/"
					k := strings.TrimPrefix(fullPath, "/mybucket/")
					if pref == "" || strings.HasPrefix(k, pref) {
						sb.WriteString(`<Contents><Key>` + k + `</Key></Contents>`)
					}
				}
				sb.WriteString(`</ListBucketResult>`)
				_, _ = w.Write([]byte(sb.String()))
				return
			}
			b, ok := objs[r.URL.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(b)
		case http.MethodDelete:
			if _, ok := objs[r.URL.Path]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			delete(objs, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	// Empty Region & nil HTTPClient exercise defaults in NewS3Disk
	s3 := storage.NewS3Disk(storage.S3Config{
		Endpoint:        srv.URL + "/",
		Bucket:          "mybucket",
		AccessKeyID:     "AKIAEXAMPLE",
		SecretAccessKey: "secret-example",
	})
	ctx := context.Background()

	// Put + verify SigV4 headers
	if err := s3.Put(ctx, "docs/b.txt", []byte("beta")); err != nil {
		t.Fatal(err)
	}
	if err := s3.Put(ctx, "docs/a.txt", []byte("s3-data")); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(lastAuth, "AWS4-HMAC-SHA256 Credential=AKIAEXAMPLE/") ||
		!strings.Contains(lastAuth, "/us-east-1/s3/aws4_request, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=") {
		t.Fatalf("unexpected SigV4 Authorization header: %q", lastAuth)
	}
	if len(lastAmzDate) != 16 || len(lastContentSHA) != 64 {
		t.Fatalf("unexpected amz headers: date=%q sha=%q", lastAmzDate, lastContentSHA)
	}

	// Get
	got, err := s3.Get(ctx, "docs/a.txt")
	if err != nil || string(got) != "s3-data" {
		t.Fatalf("expected s3-data, got %q %v", string(got), err)
	}
	if _, err := s3.Get(ctx, "docs/missing.txt"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("expected ErrNotFound on S3 Get, got %v", err)
	}

	// Size & Exists
	sz, err := s3.Size(ctx, "docs/a.txt")
	if err != nil || sz != 7 {
		t.Fatalf("expected size=7, got %d %v", sz, err)
	}
	if _, err := s3.Size(ctx, "docs/missing.txt"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("expected ErrNotFound on S3 Size, got %v", err)
	}
	if ok, err := s3.Exists(ctx, "docs/a.txt"); err != nil || !ok {
		t.Fatalf("expected S3 Exists=true, got %v %v", ok, err)
	}
	if ok, err := s3.Exists(ctx, "docs/missing.txt"); err != nil || ok {
		t.Fatalf("expected S3 Exists=false, got %v %v", ok, err)
	}

	// List (with prefix and without prefix, sorted)
	list, err := s3.List(ctx, "docs/")
	if err != nil || !reflect.DeepEqual(list, []string{"docs/a.txt", "docs/b.txt"}) {
		t.Fatalf("unexpected s3 list: %v %v", list, err)
	}
	listAll, err := s3.List(ctx, "")
	if err != nil || len(listAll) != 2 {
		t.Fatalf("unexpected s3 list all: %v %v", listAll, err)
	}

	// Copy & Move
	if err := s3.Copy(ctx, "docs/a.txt", "copied/a.txt"); err != nil {
		t.Fatal(err)
	}
	if err := s3.Copy(ctx, "docs/nope.txt", "copied/nope.txt"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("expected ErrNotFound on S3 Copy, got %v", err)
	}
	if err := s3.Move(ctx, "copied/a.txt", "moved/a.txt"); err != nil {
		t.Fatal(err)
	}
	if err := s3.Move(ctx, "copied/nope.txt", "moved/nope.txt"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("expected ErrNotFound on S3 Move, got %v", err)
	}
	if ok, _ := s3.Exists(ctx, "copied/a.txt"); ok {
		t.Fatal("expected copied/a.txt deleted after Move")
	}

	// Delete existing & 404 delete (treated as nil)
	if err := s3.Delete(ctx, "moved/a.txt"); err != nil {
		t.Fatal(err)
	}
	if err := s3.Delete(ctx, "moved/never-existed.txt"); err != nil {
		t.Fatalf("expected 404 delete to succeed, got %v", err)
	}

	// URL (default endpoint vs PublicBaseURL vs invalid key)
	if u := s3.URL("docs/a.txt"); u != srv.URL+"/mybucket/docs/a.txt" {
		t.Fatalf("unexpected S3 URL: %q", u)
	}
	if u := s3.URL("../bad"); u != "" {
		t.Fatalf("expected empty URL for invalid key, got %q", u)
	}
	s3Pub := storage.NewS3Disk(storage.S3Config{
		Endpoint:        srv.URL,
		Region:          "auto",
		Bucket:          "mybucket",
		AccessKeyID:     "AKIA",
		SecretAccessKey: "SEC",
		PublicBaseURL:   "https://cdn.example.com/",
		HTTPClient:      srv.Client(),
	})
	if u := s3Pub.URL("docs/a.txt"); u != "https://cdn.example.com/docs/a.txt" {
		t.Fatalf("unexpected S3 public URL: %q", u)
	}

	// Invalid key errors on Put/Get/Delete/Size
	if err := s3.Put(ctx, "../bad", []byte("x")); !errors.Is(err, storage.ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath on S3 Put, got %v", err)
	}
	if _, err := s3.Get(ctx, "../bad"); !errors.Is(err, storage.ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath on S3 Get, got %v", err)
	}
	if err := s3.Delete(ctx, "../bad"); !errors.Is(err, storage.ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath on S3 Delete, got %v", err)
	}
	if _, err := s3.Size(ctx, "../bad"); !errors.Is(err, storage.ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath on S3 Size, got %v", err)
	}

	// Malformed XML on List
	mu.Lock()
	badXML = true
	mu.Unlock()
	if _, err := s3.List(ctx, ""); err == nil {
		t.Fatal("expected XML decode error on S3 List")
	}
	mu.Lock()
	badXML = false
	forceStatus = http.StatusInternalServerError
	mu.Unlock()

	// HTTP 500 error status codes across all S3 operations
	if err := s3.Put(ctx, "docs/err.txt", []byte("x")); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("expected 500 error on Put, got %v", err)
	}
	if _, err := s3.Get(ctx, "docs/err.txt"); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("expected 500 error on Get, got %v", err)
	}
	if err := s3.Delete(ctx, "docs/err.txt"); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("expected 500 error on Delete, got %v", err)
	}
	if _, err := s3.List(ctx, ""); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("expected 500 error on List, got %v", err)
	}
	if _, err := s3.Size(ctx, "docs/err.txt"); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("expected 500 error on Size, got %v", err)
	}
	if ok, err := s3.Exists(ctx, "docs/err.txt"); ok || err == nil {
		t.Fatalf("expected Exists error on 500, got %v %v", ok, err)
	}

	// Invalid endpoint URL triggers http.NewRequestWithContext errors
	badEp := storage.NewS3Disk(storage.S3Config{
		Endpoint: "http://127.0.0.1\x7f",
		Bucket:   "b",
	})
	if err := badEp.Put(ctx, "a.txt", []byte("x")); err == nil {
		t.Fatal("expected NewRequest error on Put")
	}
	if _, err := badEp.Get(ctx, "a.txt"); err == nil {
		t.Fatal("expected NewRequest error on Get")
	}
	if err := badEp.Delete(ctx, "a.txt"); err == nil {
		t.Fatal("expected NewRequest error on Delete")
	}
	if _, err := badEp.List(ctx, ""); err == nil {
		t.Fatal("expected NewRequest error on List")
	}
	if _, err := badEp.Size(ctx, "a.txt"); err == nil {
		t.Fatal("expected NewRequest error on Size")
	}

	// Closed server / canceled context triggers client.Do errors
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := s3.Put(cancelCtx, "a.txt", []byte("x")); err == nil {
		t.Fatal("expected client.Do error on Put")
	}
	if _, err := s3.Get(cancelCtx, "a.txt"); err == nil {
		t.Fatal("expected client.Do error on Get")
	}
	if err := s3.Delete(cancelCtx, "a.txt"); err == nil {
		t.Fatal("expected client.Do error on Delete")
	}
	if _, err := s3.List(cancelCtx, ""); err == nil {
		t.Fatal("expected client.Do error on List")
	}
	if _, err := s3.Size(cancelCtx, "a.txt"); err == nil {
		t.Fatal("expected client.Do error on Size")
	}
}

type customPresignDisk struct{ *storage.MemoryDisk }

func (c customPresignDisk) PresignedURL(key string, ttl time.Duration, method ...string) (string, error) {
	m := "GET"
	if len(method) > 0 && method[0] != "" {
		m = method[0]
	}
	return "https://custom.presign/" + key + "?m=" + m + "&ttl=" + strconv.Itoa(int(ttl.Seconds())), nil
}

type customPlainDisk struct{ *storage.MemoryDisk }

func TestS3PutWithMetaPresignedURLAndTemporaryURL(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var lastContentType string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		lastContentType = r.Header.Get("Content-Type")
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	s3 := storage.NewS3Disk(storage.S3Config{
		Endpoint:        srv.URL,
		Region:          "auto",
		Bucket:          "uploads",
		AccessKeyID:     "AKIA123",
		SecretAccessKey: "SECRET456",
		HTTPClient:      srv.Client(),
	})

	// PutWithMeta explicit Content-Type vs auto-detected
	if err := s3.PutWithMeta(ctx, "data/doc.json", []byte(`{"ok":true}`), "application/json"); err != nil {
		t.Fatalf("PutWithMeta failed: %v", err)
	}
	mu.Lock()
	ct := lastContentType
	mu.Unlock()
	if ct != "application/json" {
		t.Fatalf("expected Content-Type application/json, got %q", ct)
	}
	if err := s3.PutWithMeta(ctx, "data/auto.txt", []byte("plain text"), ""); err != nil {
		t.Fatalf("PutWithMeta empty ct failed: %v", err)
	}
	mu.Lock()
	ct = lastContentType
	mu.Unlock()
	if !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("expected detected text/plain Content-Type, got %q", ct)
	}

	// PresignedURL: GET default, PUT direct upload, TTL clamping, invalid key, invalid endpoint
	getURL, err := s3.PresignedURL("avatars/u1.png", 10*time.Minute)
	if err != nil {
		t.Fatalf("PresignedURL GET failed: %v", err)
	}
	gu, err := url.Parse(getURL)
	if err != nil {
		t.Fatal(err)
	}
	gq := gu.Query()
	if gq.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" ||
		gq.Get("X-Amz-SignedHeaders") != "host" ||
		gq.Get("X-Amz-Expires") != "600" ||
		len(gq.Get("X-Amz-Signature")) != 64 {
		t.Fatalf("unexpected presigned GET query params: %+v", gq)
	}

	putURL, err := s3.PresignedURL("avatars/u1.png", 10*time.Minute, "put")
	if err != nil {
		t.Fatalf("PresignedURL PUT failed: %v", err)
	}
	if putURL == getURL {
		t.Fatal("PUT presigned URL signature must differ from GET")
	}

	// TTL clamping (< 1s -> 1, > 7d -> 604800)
	minURL, err := s3.PresignedURL("a.txt", 0)
	if err != nil || !strings.Contains(minURL, "X-Amz-Expires=1") {
		t.Fatalf("expected X-Amz-Expires=1 clamp, got %q %v", minURL, err)
	}
	maxURL, err := s3.PresignedURL("a.txt", 30*24*time.Hour)
	if err != nil || !strings.Contains(maxURL, "X-Amz-Expires=604800") {
		t.Fatalf("expected X-Amz-Expires=604800 clamp, got %q %v", maxURL, err)
	}

	// Invalid key & invalid endpoint errors
	if _, err := s3.PresignedURL("../escape", time.Minute); !errors.Is(err, storage.ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath on PresignedURL, got %v", err)
	}
	badS3 := storage.NewS3Disk(storage.S3Config{Endpoint: "not-a-url", Bucket: "b"})
	if _, err := badS3.PresignedURL("a.txt", time.Minute); err == nil {
		t.Fatal("expected invalid endpoint error on PresignedURL")
	}

	// TemporaryURL across S3Disk, LocalDisk, MemoryDisk, default disk, custom disks, and invalid key
	origDef := storage.Default()
	t.Cleanup(func() { storage.RegisterDisk("default", origDef) })

	storage.SetSigningKey([]byte("temp-url-secret"))
	localDisk := storage.NewLocalDisk(t.TempDir(), "https://app.test/files")
	memDisk := storage.NewMemoryDisk("https://mem.test/files")
	storage.RegisterDisk("s3_temp", s3)
	storage.RegisterDisk("local_temp", localDisk)
	storage.RegisterDisk("mem_temp", memDisk)
	storage.RegisterDisk("default", memDisk)
	storage.RegisterDisk("custom_presign", customPresignDisk{memDisk})
	storage.RegisterDisk("custom_plain", customPlainDisk{memDisk})

	// S3 disk via TemporaryURL (PUT)
	tuS3, err := storage.TemporaryURL(ctx, "s3_temp", "photos/1.jpg", 5*time.Minute, "PUT")
	if err != nil || !strings.Contains(tuS3, "X-Amz-Signature=") || !strings.Contains(tuS3, "X-Amz-Expires=300") {
		t.Fatalf("unexpected S3 TemporaryURL: %q %v", tuS3, err)
	}

	// LocalDisk via TemporaryURL -> SignedURL verifiable
	tuLocal, err := storage.TemporaryURL(ctx, "local_temp", "photos/1.jpg", time.Minute)
	if err != nil {
		t.Fatalf("LocalDisk TemporaryURL failed: %v", err)
	}
	lu, _ := url.Parse(tuLocal)
	if !strings.HasPrefix(tuLocal, "https://app.test/files/photos/1.jpg?") || !storage.VerifySignedURLFor("local_temp", "GET", "photos/1.jpg", lu.Query()) || storage.VerifySignedURL("photos/1.jpg", lu.Query()) {
		t.Fatalf("unexpected LocalDisk TemporaryURL: %q", tuLocal)
	}

	// MemoryDisk via TemporaryURL & empty diskName falling back to default
	tuMem, err := storage.TemporaryURL(ctx, "", "photos/2.jpg", time.Minute)
	if err != nil {
		t.Fatalf("Default TemporaryURL failed: %v", err)
	}
	muURL, _ := url.Parse(tuMem)
	if !strings.HasPrefix(tuMem, "https://mem.test/files/photos/2.jpg?") || !storage.VerifySignedURL("photos/2.jpg", muURL.Query()) {
		t.Fatalf("unexpected MemoryDisk TemporaryURL: %q", tuMem)
	}

	// Custom disks
	tuCustP, err := storage.TemporaryURL(ctx, "custom_presign", "a/b.txt", 30*time.Second, "PUT")
	if err != nil || tuCustP != "https://custom.presign/a/b.txt?m=PUT&ttl=30" {
		t.Fatalf("unexpected custom presign TemporaryURL: %q %v", tuCustP, err)
	}
	tuCustPlain, err := storage.TemporaryURL(ctx, "custom_plain", "a/b.txt", time.Minute)
	if err != nil {
		t.Fatalf("custom plain TemporaryURL failed: %v", err)
	}
	cpURL, _ := url.Parse(tuCustPlain)
	if !storage.VerifySignedURLFor("custom_plain", "GET", "a/b.txt", cpURL.Query()) {
		t.Fatalf("unexpected custom plain TemporaryURL: %q", tuCustPlain)
	}

	// Invalid key on TemporaryURL
	if _, err := storage.TemporaryURL(ctx, "s3_temp", "../../bad", time.Minute); !errors.Is(err, storage.ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath on TemporaryURL, got %v", err)
	}
}
