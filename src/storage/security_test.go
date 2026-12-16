package storage_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/lyn-framework/lyn-go/src/storage"
)

// Finding 6: ".." segments are rejected, never normalised into another user's prefix.
func TestStorageRejectsTraversalInsteadOfCleaning(t *testing.T) {
	ctx := context.Background()
	for name, d := range map[string]storage.Disk{
		"memory": storage.NewMemoryDisk("/s"),
		"local":  storage.NewLocalDisk(t.TempDir(), "/s"),
	} {
		if err := d.Put(ctx, "users/u2/secret.txt", []byte("u2-secret")); err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{
			"users/u1/../u2/secret.txt", "users/./u2/secret.txt", "users//u2/secret.txt", "users/u2/",
			"users/u2/secret.txt\x00.png", "a?b", "a#b", `users\u2\secret.txt`, "ctl\x01", "..", "a/..",
		} {
			if b, err := d.Get(ctx, bad); !errors.Is(err, storage.ErrInvalidPath) {
				t.Fatalf("%s: Get(%q) = %q, %v; want ErrInvalidPath", name, bad, b, err)
			}
			if err := d.Put(ctx, bad, []byte("x")); !errors.Is(err, storage.ErrInvalidPath) {
				t.Fatalf("%s: Put(%q) = %v", name, bad, err)
			}
		}
		for _, good := range []string{"..hidden", "dir/..config", "v1..2/a.txt", "/leading.txt", "a b/ü+%.txt"} {
			if err := d.Put(ctx, good, []byte("ok")); err != nil {
				t.Fatalf("%s: Put(%q) falsely rejected: %v", name, good, err)
			}
			if b, err := d.Get(ctx, good); err != nil || string(b) != "ok" {
				t.Fatalf("%s: Get(%q) = %q %v", name, good, b, err)
			}
		}
		if u := d.URL("a b/c#.txt"); u != "" {
			t.Fatalf("%s: URL for invalid key: %q", name, u)
		}
		if u := d.URL("a b/c.txt"); u != "/s/a%20b/c.txt" {
			t.Fatalf("%s: unescaped URL %q", name, u)
		}
	}
}

// Finding 13: signed URLs escape keys and bind disk + method.
func TestSignedURLEscapingAndBinding(t *testing.T) {
	storage.SetSigningKey([]byte("bind-key"))
	key := "reports/q 1?#.pdf"
	signed := storage.SignedURL("https://app.test/files", key, time.Minute)
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatal(err)
	}
	if u.Path != "/files/"+key || u.Fragment != "" {
		t.Fatalf("key not escaped: path=%q frag=%q (%s)", u.Path, u.Fragment, signed)
	}
	if !storage.VerifySignedURL(u.Path[len("/files/"):], u.Query()) {
		t.Fatal("escaped key failed to verify")
	}

	priv := storage.SignedURLFor("private", http.MethodGet, "https://app.test/p", "a.txt", time.Minute)
	pu, _ := url.Parse(priv)
	if !storage.VerifySignedURLFor("private", "get", "a.txt", pu.Query()) || !storage.VerifySignedURLFor("private", http.MethodHead, "a.txt", pu.Query()) {
		t.Fatal("expected private GET/HEAD to verify")
	}
	if storage.VerifySignedURLFor("public", http.MethodGet, "a.txt", pu.Query()) || storage.VerifySignedURL("a.txt", pu.Query()) {
		t.Fatal("signature not bound to disk name")
	}
	if storage.VerifySignedURLFor("private", http.MethodPut, "a.txt", pu.Query()) {
		t.Fatal("signature not bound to method")
	}
	// Length-prefixed fields: moving bytes between disk name and key must not verify.
	if storage.VerifySignedURLFor("privat", http.MethodGet, "ea.txt", pu.Query()) {
		t.Fatal("ambiguous field encoding")
	}

	storage.RegisterDisk("uploads_disk", storage.NewMemoryDisk("https://app.test/up"))
	put, err := storage.TemporaryURL(context.Background(), "uploads_disk", "in/x y.bin", time.Minute, "put")
	if err != nil {
		t.Fatal(err)
	}
	pq, _ := url.Parse(put)
	if pq.EscapedPath() != "/up/in/x%20y.bin" || !storage.VerifySignedURLFor("uploads_disk", http.MethodPut, "in/x y.bin", pq.Query()) ||
		storage.VerifySignedURLFor("uploads_disk", http.MethodGet, "in/x y.bin", pq.Query()) {
		t.Fatalf("TemporaryURL PUT binding failed: %s", put)
	}
}
