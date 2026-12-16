# `src/storage`: files and uploads

```go
import (
    "github.com/lynjsx/lyn-go/lyn"
    "github.com/lynjsx/lyn-go/src/storage"
)
```

`src/storage` saves and reads files (uploads, generated PDFs, CSV exports, images) through one
`Disk` interface, so the same code works with a folder on your server, an in-memory disk for tests,
or an S3-compatible bucket (AWS S3, Cloudflare R2, MinIO). It also makes
[signed URLs](glossary.md#signed-url): links that let someone download one file for a limited time
without logging in. Together with `*lyn.UploadedFile` it covers the whole path from "the user picks a
file in the browser" to "the file is stored and can be downloaded". Use it for file contents; store
only the file's key (its name on the disk) in your database. Don't use it for small structured
data, which belongs in [`src/db`](db.md).

Words used on this page:

- **Disk**: where files go. `LocalDisk` = a folder, `MemoryDisk` = RAM (tests), `S3Disk` = a bucket.
- **Key**: the file's path on the disk, such as `avatars/7e94fceb.png`. Keys use `/` like folders,
  but a disk has no real folders: `List("avatars/")` just finds keys that start with that text.
- **Multipart upload**: the format (`multipart/form-data`) a browser uses to send a file to a server.
  Lyn parses it for you and hands your function a `*lyn.UploadedFile`.
- **Signed URL / presigned URL**: a link with an expiry time and a signature. If anyone changes the
  key or the expiry, the signature no longer matches and the server refuses the link. "Presigned
  URL" is S3's name for the same idea; the bucket checks it, not your server.
- **MIME type**: the kind of file, such as `image/png`. The browser sends one with each file, but a
  client can send anything, so Lyn also "sniffs" the first bytes (see
  [how the type is decided](#multipart-uploads-lynuploadedfile)).

**Contents:** [Quick start](#quick-start) · [Use cases](#use-cases) ·
[Common mistakes](#common-mistakes) · [FAQ](#faq) · [Reference](#reference)

## Quick start

Upload a file with `curl`, then download it again through a link that expires in 15 minutes.

**File: `main.go`**

```go
package main

import (
	"log"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/storage"
)

func main() {
	_ = config.LoadEnv(".env")

	// Files are saved under ./storage/files. URLs for them start with /files,
	// which is the download endpoint in ui/api/files.lyng.
	storage.RegisterDisk("default", storage.NewLocalDisk("storage/files", "/files"))

	// The secret that signs download links. It must stay the same across
	// restarts and on every server, or links stop working.
	key := config.Env("APP_KEY")
	if len(key) < 32 {
		log.Fatal("set APP_KEY to a random string of at least 32 characters")
	}
	storage.SetSigningKey([]byte(key))

	lyn.FromConfig("lyn.json").MustRun()
}
```

**File: `.env`** (create the value with `openssl rand -hex 32`; never commit a real one)

```env
APP_KEY=change-me-to-the-output-of-openssl-rand-hex-32
```

**File: `ui/api/files.lyng`**

```go
package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/storage"
)

// UploadFile accepts a multipart form field named "file" (the parameter name).
//
//lyn:route POST /api/files
func UploadFile(ctx context.Context, file *lyn.UploadedFile) (map[string]any, error) {
	// Check size, type and extension before saving anything. A failure is an
	// HTTP 422 response with the reason per field.
	if err := file.Validate(lyn.UploadRules{
		MaxBytes:          5 << 20, // 5 MiB
		AllowedMIMEs:      []string{"image/*", "application/pdf"},
		AllowedExtensions: []string{"png", "jpg", "jpeg", "pdf"},
	}); err != nil {
		return nil, err
	}

	// Never use the client's file name as the key: it can clash with other
	// users' files. The content hash is unique per content.
	key := "docs/" + file.Hash()[:16] + "." + file.Extension()

	data, err := file.Bytes()
	if err != nil {
		return nil, err
	}
	if err := storage.Default().Put(ctx, key, data); err != nil {
		return nil, err
	}

	// A link that works for 15 minutes, for this file only.
	url, err := storage.TemporaryURL(ctx, "default", key, 15*time.Minute)
	if err != nil {
		return nil, err
	}
	return map[string]any{"key": key, "url": url}, nil
}

// DownloadFile serves /files/docs/<name>?expires=...&signature=...
//
//lyn:route GET /files/{folder}/{name}
func DownloadFile(ctx context.Context, folder string, name string) (*lyn.Response, error) {
	key := folder + "/" + name
	r := lyn.Request(ctx)

	// Reject links that were changed, or that are past their expiry time.
	if !storage.VerifySignedURLFor("default", r.Method, key, r.URL.Query()) {
		return nil, lyn.NewRpcError("This link is invalid or has expired", http.StatusForbidden)
	}

	data, err := storage.Default().Get(ctx, key)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, lyn.NewRpcError("File not found", http.StatusNotFound)
	}
	if err != nil {
		return nil, err
	}
	return &lyn.Response{
		Status: http.StatusOK,
		Headers: http.Header{
			"Content-Type":           {http.DetectContentType(data)}, // sniffed from the first bytes
			"X-Content-Type-Options": {"nosniff"},                    // browsers must trust Content-Type
			"Cache-Control":          {"private, no-store"},          // don't let shared caches keep private files
		},
		Body: data,
	}, nil
}
```

Try it with `lyn serve` running:

```bash
curl -F "file=@./photo.png" http://127.0.0.1:8080/api/files
# {"key":"docs/7e94fceb2dca510c.png","url":"/files/docs/7e94fceb2dca510c.png?expires=1797396802&signature=6326..."}

curl -o copy.png "http://127.0.0.1:8080/files/docs/7e94fceb2dca510c.png?expires=1797396802&signature=6326..."
curl -i http://127.0.0.1:8080/files/docs/7e94fceb2dca510c.png   # no signature → 403
```

A file that fails `Validate` gets `422 {"error":"...","data":{"errors":{"file":["Unsupported file type 'text/plain'."]}}}`;
a request without a `file` field gets `400 {"error":"Missing uploaded file \"file\""}`.

## Use cases

### Let users upload an avatar with a progress bar

Use this for any upload started from a page: the browser shows 0–100% while the file is sent.

**File: `ui/api/avatars.lyng`**

```go
package api

import (
	"context"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/storage"
)

type AvatarResult struct {
	Key string `json:"key"`
	URL string `json:"url"`
}

//lyn:route POST /api/avatars
func UploadAvatar(ctx context.Context, file *lyn.UploadedFile) (AvatarResult, error) {
	if err := file.Validate(lyn.UploadRules{
		MaxBytes:          2 << 20, // 2 MiB is plenty for a profile picture
		AllowedMIMEs:      []string{"image/png", "image/jpeg", "image/webp"},
		AllowedExtensions: []string{"png", "jpg", "jpeg", "webp"},
	}); err != nil {
		return AvatarResult{}, err
	}
	data, err := file.Bytes()
	if err != nil {
		return AvatarResult{}, err
	}
	key := "avatars/" + file.Hash()[:16] + "." + file.Extension()
	if err := storage.Default().Put(ctx, key, data); err != nil {
		return AvatarResult{}, err
	}
	url, err := storage.TemporaryURL(ctx, "default", key, time.Hour)
	return AvatarResult{Key: key, URL: url}, err
}
```

**File: `ui/pages/avatar.lyng`** (the page at `/avatar`; `app` is the module name in `go.mod`)

```go
package pages

import (
	"github.com/lynjsx/lyn-go/lyn"

	"app/ui/api"
)

// Avatar is the page at /avatar.
func Avatar() lyn.Node {
	lyn.PageTitle("Profile picture")

	// lyn.Call(...) returns six values. Because we use the 6th (progress),
	// the upload goes through XMLHttpRequest and progress moves from 0 to 100.
	// CallLazy(true): don't call the URL on page load, wait for upload(...).
	res, status, errMsg, loading, upload, progress := lyn.Call[api.AvatarResult](
		"/api/avatars",
		lyn.CallMethod("POST"),
		lyn.CallLazy(true),
	)

	return (
		<main>
			<h1>Profile picture</h1>
			<input type="file" accept="image/png,image/jpeg,image/webp"
				onChange={(e) => upload(e.target.files[0])} />
			{loading ? <progress max="100" value={progress}>{progress}%</progress> : nil}
			{errMsg != "" ? <p class="error">{errMsg}</p> : nil}
			{status == "success" ? <img src={res.URL} alt="Your new profile picture" width="128" /> : nil}
		</main>
	)
}
```

`upload(file)` wraps the `File` in `FormData` under the field name `"file"`, which matches the
`file` parameter of `UploadAvatar`. The download endpoint from the quick start serves the image.
In a real app, also save `res.Key` on the user's row in the database.

### Store files on S3, Cloudflare R2 or MinIO

Use a bucket when you run more than one server, or when files should outlive the server's disk.
Your upload and download code doesn't change: it uses `storage.Default()`.

**File: `files/s3setup.go`** (call `files.UseS3()` in `main.go` instead of registering a `LocalDisk`)

```go
package files

import (
	"github.com/lynjsx/lyn-go/src/config"
	"github.com/lynjsx/lyn-go/src/storage"
)

// UseS3 makes an S3-compatible bucket the default disk. The same code works
// for AWS S3, Cloudflare R2 and MinIO: only the endpoint and region change.
func UseS3() {
	disk := storage.NewS3Disk(storage.S3Config{
		// AWS: https://s3.<region>.amazonaws.com
		// R2:  https://<account-id>.r2.cloudflarestorage.com (Region "auto")
		// MinIO on your laptop: http://127.0.0.1:9000
		Endpoint:        config.Env("S3_ENDPOINT", "http://127.0.0.1:9000"),
		Region:          config.Env("S3_REGION", "us-east-1"),
		Bucket:          config.Env("S3_BUCKET", "uploads"),
		AccessKeyID:     config.Env("S3_ACCESS_KEY_ID"),
		SecretAccessKey: config.Env("S3_SECRET_ACCESS_KEY"),
		// Optional: a CDN or public bucket URL used by disk.URL(key).
		PublicBaseURL: config.Env("S3_PUBLIC_URL"),
	})
	storage.RegisterDisk("default", disk)
}
```

```env
# .env
S3_ENDPOINT=https://s3.eu-west-1.amazonaws.com
S3_REGION=eu-west-1
S3_BUCKET=my-app-uploads
S3_ACCESS_KEY_ID=change-me
S3_SECRET_ACCESS_KEY=change-me
```

With an `S3Disk`, `storage.TemporaryURL(...)` returns a presigned bucket URL, so downloads go
straight from the bucket to the browser and your download endpoint isn't needed. Keep the bucket
private: presigned URLs work without making anything public.

### Let the browser upload straight to the bucket (presigned PUT)

Use this for very large files (videos): the browser sends the file directly to S3, so it never
passes through your server. It needs an `S3Disk` as the default disk.

**File: `ui/api/direct.lyng`** (uses `newID()` from the next file)

```go
package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/storage"
)

type UploadTicket struct {
	Key       string `json:"key"`
	UploadURL string `json:"upload_url"`
}

// StartVideoUpload returns a URL the browser can PUT one file to, straight
// to the bucket. The file never passes through this server.
//
//lyn:route POST /api/videos/start
func StartVideoUpload(ctx context.Context) (UploadTicket, error) {
	key := "videos/" + newID() + ".mp4" // the server picks the key, not the browser
	url, err := storage.TemporaryURL(ctx, "default", key, 15*time.Minute, "PUT")
	if err != nil {
		return UploadTicket{}, err
	}
	return UploadTicket{Key: key, UploadURL: url}, nil
}

// FinishVideoUpload runs after the browser's PUT succeeded. The bucket does
// not check size or type for us, so we check here before trusting the file.
//
//lyn:route POST /api/videos/finish
func FinishVideoUpload(ctx context.Context, key string) (map[string]any, error) {
	if !strings.HasPrefix(key, "videos/") {
		return nil, lyn.NewRpcError("Unknown upload", http.StatusBadRequest)
	}
	size, err := storage.Default().Size(ctx, key)
	if err != nil {
		return nil, lyn.NewRpcError("Upload not found", http.StatusNotFound)
	}
	if size > 500<<20 { // 500 MiB
		_ = storage.Default().Delete(ctx, key)
		return nil, lyn.NewRpcError("Video is too large", http.StatusUnprocessableEntity)
	}
	return map[string]any{"key": key, "size": size}, nil
}
```

**File: `ui/api/ids.lyng`**

```go
package api

import (
	"crypto/rand"
	"encoding/hex"
)

// newID returns 32 random hex characters, hard to guess and unique enough for file keys.
func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
```

The flow is: `POST /api/videos/start` → the browser sends `PUT <upload_url>` with the raw file as
the body → `POST /api/videos/finish {"key": "..."}`. You can test the middle step with
`curl -X PUT --upload-file clip.mp4 "<upload_url>"`.

Two limits to know:

- `lyn.Call` always wraps a `File` in `FormData`, and S3 expects the raw file as the PUT body, so
  `lyn.Call` can't do the middle step. Use a few lines of your own JavaScript
  (`fetch(uploadURL, {method: "PUT", body: file})`) for it, or upload through your server with the
  next use case.
- The bucket needs a CORS rule that allows `PUT` from your site's origin, or the browser blocks the
  request.

On a `LocalDisk` or `MemoryDisk`, `TemporaryURL(..., "PUT")` returns an HMAC-signed URL instead,
and you must write the `PUT` endpoint that verifies it with `VerifySignedURLFor`.

### Save large uploads without loading them into memory

Use `PutStream` for big files such as videos, so a 200 MiB upload doesn't need 200 MiB of RAM.

**File: `ui/api/videos.lyng`**

```go
package api

import (
	"context"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/storage"
)

//lyn:route POST /api/videos
func UploadVideo(ctx context.Context, file *lyn.UploadedFile) (map[string]any, error) {
	if err := file.Validate(lyn.UploadRules{
		MaxBytes:          200 << 20, // 200 MiB; App.MaxUploadBytes must be at least this big
		AllowedMIMEs:      []string{"video/mp4", "video/webm"},
		AllowedExtensions: []string{"mp4", "webm"},
	}); err != nil {
		return nil, err
	}

	// Open gives a reader over the upload. Files above App.UploadMemoryLimit
	// (8 MiB by default) are already in a temporary file, not in RAM.
	f, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer f.Close()

	// PutStream copies the reader to the disk in small chunks, so a 200 MiB
	// video never sits in memory. LocalDisk and S3Disk both stream.
	key := "videos/" + newID() + "." + file.Extension()
	if err := storage.PutStream(ctx, storage.Default(), key, f, file.Size); err != nil {
		return nil, err
	}
	return map[string]any{"key": key, "size": file.Size}, nil
}
```

The whole request body is capped by `app.MaxUploadBytes` (32 MiB by default). Raise it in
`main.go` before `MustRun`:

```go
app := lyn.FromConfig("lyn.json")
app.MaxUploadBytes = 250 << 20 // 250 MiB per request; bigger bodies get HTTP 413
app.MustRun()
```

### List, rename and delete a user's files

Use this for a "My files" screen. Keep each user's files under their own key prefix.

**File: `files/manage.go`**

```go
package files

import (
	"context"
	"fmt"
	"strings"

	"github.com/lynjsx/lyn-go/src/storage"
)

type FileInfo struct {
	Key  string
	Name string
	Size int64
}

// userPrefix is the "folder" that holds one user's files.
func userPrefix(userID int64) string {
	return fmt.Sprintf("users/%d/", userID)
}

// ListUserFiles returns every file of one user with its size.
func ListUserFiles(ctx context.Context, userID int64) ([]FileInfo, error) {
	disk := storage.Default()
	prefix := userPrefix(userID) // "users/4/"
	keys, err := disk.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	out := make([]FileInfo, 0, len(keys))
	for _, key := range keys {
		// LocalDisk and MemoryDisk drop the trailing "/" of the prefix, so
		// "users/4/" also returns "users/42/...". Keep only exact matches.
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		size, err := disk.Size(ctx, key)
		if err != nil {
			return nil, err
		}
		out = append(out, FileInfo{Key: key, Name: strings.TrimPrefix(key, prefix), Size: size})
	}
	return out, nil
}

// RenameUserFile moves a file inside the user's folder. newName comes from
// the user, so it may contain "../": the disk rejects such keys with
// storage.ErrInvalidPath, and we also refuse "/" to stay in the folder.
func RenameUserFile(ctx context.Context, userID int64, oldName, newName string) error {
	if strings.Contains(newName, "/") {
		return storage.ErrInvalidPath
	}
	return storage.Default().Move(ctx, userPrefix(userID)+oldName, userPrefix(userID)+newName)
}

// DeleteUserFile removes one file. Deleting a missing file is not an error.
func DeleteUserFile(ctx context.Context, userID int64, name string) error {
	return storage.Default().Delete(ctx, userPrefix(userID)+name)
}
```

Take `userID` from the logged-in session (see [auth.md](auth.md)), never from a form field, or
anyone could list someone else's files.

### Serve public files such as product images

Use this for files everyone may see. Lyn already serves every file under `public/` (and never lists
folders), so a `LocalDisk` rooted inside `public/` needs no download endpoint and no signature.

**File: `files/public.go`**

```go
package files

import (
	"context"
	"fmt"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/storage"
)

// SaveProductImage stores an image on the "public" disk and returns the URL
// to put in <img src="...">. Register the disk once in main.go:
//
//	storage.RegisterDisk("public", storage.NewLocalDisk("public/media", "/media"))
//
// Lyn already serves every file under public/ (no directory listings), so
// public/media/products/7/ab12.png is available at /media/products/7/ab12.png.
func SaveProductImage(ctx context.Context, productID int64, file *lyn.UploadedFile) (string, error) {
	if err := file.Validate(lyn.UploadRules{
		MaxBytes:          3 << 20,
		AllowedMIMEs:      []string{"image/*"},
		AllowedExtensions: []string{"png", "jpg", "jpeg", "webp"},
	}); err != nil {
		return "", err
	}
	data, err := file.Bytes()
	if err != nil {
		return "", err
	}
	disk := storage.DiskByName("public")
	key := fmt.Sprintf("products/%d/%s.%s", productID, file.Hash()[:12], file.Extension())
	if err := disk.Put(ctx, key, data); err != nil {
		return "", err
	}
	return disk.URL(key), nil // "/media/products/7/<hash>.png"
}
```

`public/` is found next to `lyn.json`, while `NewLocalDisk("public/media", ...)` is relative to the
working directory; start the app from the project folder so both point to the same place. Never put
private files on this disk.

### Test an upload endpoint

Use an in-memory disk in tests: nothing touches your real folder or bucket, and each test starts
empty.

**File: `upload_test.go`** (next to `main.go`; tests the quick start endpoints)

```go
package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/lyntest"
	"github.com/lynjsx/lyn-go/src/storage"
)

func TestUploadAndDownload(t *testing.T) {
	// An empty in-memory default disk whose URLs start with /files, like the real one.
	disk := storage.NewMemoryDisk("/files")
	storage.RegisterDisk("default", disk)
	storage.SetSigningKey([]byte("test-signing-key-test-signing-key"))

	c := lyntest.New(t, lyn.FromConfig("lyn.json"))

	// These 8 bytes are the PNG file signature, so the content is sniffed as image/png.
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 64)...)
	res := c.PostMultipart("/api/files",
		map[string]*lyn.UploadedFile{"file": lyn.FakeUploadedFile("cat.png", png, "image/png")},
		nil,
	).AssertOK()

	var out struct {
		Key string `json:"key"`
		URL string `json:"url"`
	}
	if err := json.Unmarshal([]byte(res.BodyString()), &out); err != nil {
		t.Fatal(err)
	}
	if ok, _ := disk.Exists(context.Background(), out.Key); !ok {
		t.Fatalf("%s was not stored", out.Key)
	}

	c.Get(out.URL).AssertOK().AssertHeader("Content-Type", "image/png")
	c.Get("/files/" + out.Key).AssertForbidden() // no signature

	// An HTML page sent as "cat.png" is rejected: its content is sniffed as text/html.
	html := []byte("<html><body>not a cat</body></html>")
	c.PostMultipart("/api/files",
		map[string]*lyn.UploadedFile{"file": lyn.FakeUploadedFile("cat.png", html, "image/png")},
		nil,
	).AssertStatus(422)
}
```

`storage.Fake()` is a shortcut that installs `NewMemoryDisk("/storage")` as the default disk and
returns it; `lyntest.FakeAll(t)` fakes storage together with the other subsystems.

## Common mistakes

| Symptom | Cause | Fix |
|---|---|---|
| Download links stop working after a restart, or work on one server but not another | No signing key was set, so each process made up a random one. | Call `storage.SetSigningKey` at startup with the same secret everywhere (from `APP_KEY`, see [config.md](config.md)). |
| Every download link returns 403 | The link was made for one disk name and checked with another: `TemporaryURL(ctx, "default", ...)` must be checked with `VerifySignedURLFor("default", ...)`; `SignedURL`/`TemporaryURL(ctx, "", ...)` with `VerifySignedURL`. | Use the same disk name on both sides. Also pass the request method (`r.Method`). |
| `storage: invalid path` | The key has `..`, `.`, an empty segment (`a//b`, a trailing `/`), `\`, `?`, `#` or a control character. Keys are rejected, never cleaned. | Build keys from values you control (hash, random id, database id). Don't put the client's file name in the key. |
| `List("users/4/")` also returns `users/42/...` | `LocalDisk` and `MemoryDisk` strip the trailing `/` from the prefix. | Filter the result with `strings.HasPrefix(key, prefix)` (see the list use case). `S3Disk` keeps the `/`. |
| Files written to a named disk end up somewhere else | `DiskByName` returns the default disk when the name isn't registered (a typo such as `"pubilc"`). | Register every disk in `main.go` and keep names in constants. |
| A file saved after the handler returned is empty or missing | Upload temp files are deleted when the request ends. | Save (`Put`, `PutStream`, `SaveTo`) inside the handler, before returning. Pass bytes, not the `*lyn.UploadedFile`, to background jobs. |
| `413 {"error":"Upload too large"}` | The request is bigger than `app.MaxUploadBytes` (32 MiB by default). | Raise `app.MaxUploadBytes`, and keep `UploadRules.MaxBytes` for the per-file limit. |
| `400 Missing uploaded file "file"` | The form field name doesn't match the Go parameter name. | Name the form field like the parameter (`-F "file=@..."` for `file *lyn.UploadedFile`). |
| `422 Unsupported file type` for a valid-looking file | When the content is recognised (image, PDF, ZIP, HTML, ...), the sniffed type replaces what the browser said. A `.docx` sniffs as `application/zip`. | Allow the type that is actually detected (`file.MIME` shows it), or check `file.Extension()` instead. |
| A file declared `image/png` but containing plain text was accepted | Content that sniffs as `text/plain` or unknown bytes keeps the type the client declared. | Don't rely on `AllowedMIMEs` alone: serve stored files with a type sniffed from the bytes (as the quick start does) and add `X-Content-Type-Options: nosniff`. |
| Uploaded images don't show at `/storage/...` | The default disk (`storage/app`, URLs `/storage/...`) has no route that serves it. | Register your own disk and serve it: a download endpoint (quick start) or a disk inside `public/` (public files use case). |
| A presigned PUT from the browser fails with a CORS error | The bucket doesn't allow `PUT` from your site. | Add a CORS rule on the bucket for your origin and the `PUT` method. |

## FAQ

**Which disk should I start with?** `LocalDisk` while you have one server. Move to `S3Disk` when you
add a second server or want backups handled by the provider; your code keeps calling
`storage.Default()`.

**Where is the default disk if I register nothing?** A `LocalDisk` at `storage/app` (relative to the
working directory) with URLs under `/storage`, also registered as `"local"`. Nothing serves that
URL, so register your own disk.

**Can I keep the original file name?** Store it in your database next to the key, and send it back
when downloading with a `Content-Disposition: attachment; filename="..."` header. Don't use it as
the key.

**How do I check a file's type when I only have bytes, not an upload?** `http.DetectContentType(data)`
from the standard library, which is what Lyn uses.

**Does `S3Disk` support multipart uploads to S3, session tokens or virtual-hosted URLs?** No. It
sends single-request `PUT`s, signs with an access key and secret only (no `X-Amz-Security-Token`),
and uses path-style URLs (`<endpoint>/<bucket>/<key>`). `List` returns the first page of results
(up to 1,000 keys on AWS). For more than that, implement the `storage.Disk` interface with the AWS
SDK and register it.

**Can I keep files on several disks?** Yes. Register each with a name, for example
`storage.RegisterDisk("public", ...)` and `storage.RegisterDisk("private", ...)`, then use
`storage.DiskByName("public")` and `storage.TemporaryURL(ctx, "private", key, ttl)`.

## Reference

### Storage API (`src/storage`)

```go
var ErrInvalidPath = errors.New("storage: invalid path")
var ErrNotFound = errors.New("storage: object not found")

type Disk interface {
    Put(ctx context.Context, key string, data []byte) error
    Get(ctx context.Context, key string) ([]byte, error)   // ErrNotFound when missing
    Delete(ctx context.Context, key string) error          // missing key = no error (Local/Memory)
    Exists(ctx context.Context, key string) (bool, error)
    Size(ctx context.Context, key string) (int64, error)   // ErrNotFound when missing
    List(ctx context.Context, prefix string) ([]string, error) // sorted keys starting with prefix
    Copy(ctx context.Context, src, dst string) error
    Move(ctx context.Context, src, dst string) error       // Copy, then Delete
    URL(key string) string                                 // BaseURL + "/" + escaped key; "" for an invalid key
}

func RegisterDisk(name string, d Disk) // name="default" replaces Default()
func Default() Disk                    // LocalDisk("storage/app", "/storage") until replaced
func DiskByName(name string) Disk      // falls back to Default() for unknown names

func NewLocalDisk(root, baseURL string) *LocalDisk
func NewMemoryDisk(baseURL string) *MemoryDisk
func Fake(name ...string) *MemoryDisk // registers NewMemoryDisk("/storage") as "default" (or name)
func NewS3Disk(cfg S3Config) *S3Disk

// Signed & temporary URLs
func SetSigningKey(secret []byte) // default: 32 random bytes per process
func SignedURL(baseURL, key string, ttl time.Duration) string // GET, not bound to a disk
func VerifySignedURL(key string, query url.Values) bool
func SignedURLFor(diskName, method, baseURL, key string, ttl time.Duration) string
func VerifySignedURLFor(diskName, method, key string, query url.Values) bool
func TemporaryURL(ctx context.Context, diskName, key string, ttl time.Duration, method ...string) (string, error)

// S3Disk extra methods
func (s *S3Disk) PutWithMeta(ctx context.Context, key string, data []byte, contentType string) error
func (s *S3Disk) PresignedURL(key string, ttl time.Duration, method ...string) (string, error) // "GET" (default) or "PUT"
```

- `TemporaryURL(ctx, diskName, key, ttl, method...)` dispatches automatically: on `*S3Disk` it generates a pure-Go AWS SigV4 presigned URL (supporting `"GET"` downloads and `"PUT"` direct browser uploads, clamped to 1s..7d); on `*LocalDisk` and `*MemoryDisk` it returns an HMAC-SHA256 `SignedURLFor(diskName, method, ...)` bound to the disk name **as passed** and the method, so verify with `storage.VerifySignedURLFor(diskName, r.Method, key, r.URL.Query())` (HEAD verifies as GET). Passing `diskName == ""` uses the `"default"` disk and signs with an empty disk name, which `VerifySignedURL` accepts.
- Signed URLs look like `<baseURL>/<escaped key>?expires=<unix seconds>&signature=<hex>`. The key
  passed to `VerifySignedURL*` is the decoded key (`folder + "/" + name` from the route).
- `LocalDisk` writes files with mode `0644` and creates parent folders with `0755`.

#### Streaming puts

```go
type StreamPutter interface {
	PutStream(ctx context.Context, key string, r io.Reader, size int64) error
}
func PutStream(ctx context.Context, d Disk, key string, r io.Reader, size int64) error
```

`storage.PutStream` stores `size` bytes from `r` (size < 0: until EOF) without holding them in
memory when the disk is a `StreamPutter`, and falls back to `Put` (reading `r` into memory)
otherwise. `LocalDisk` writes a temporary file in the target directory and renames it into place,
so readers never see a partial object and a failed or short stream leaves the old object intact.
`S3Disk` hashes a seekable reader (such as `UploadedFile.Open()`) first so the request is fully
SigV4-signed, sends other readers with `UNSIGNED-PAYLOAD`, and detects the `Content-Type` from the
first 512 bytes. Use it for uploads above `App.UploadMemoryLimit`:

```go
f, err := file.Open()
if err != nil {
	return err
}
defer f.Close()
err = storage.PutStream(ctx, storage.Default(), key, f, file.Size)
```

#### Key rules

Object keys are validated, never normalised. `ErrInvalidPath` is returned for empty keys, `.` / `..`
segments (`users/u1/../u2/secret.txt`), empty segments (`a//b`, trailing `/`), `\`, `?`, `#`, NUL and
other control characters. Names that merely contain dots (`..hidden`, `v1..2`) are fine; one leading
`/` is stripped. S3 object paths are encoded with SigV4 `UriEncode` per segment (spaces, `+`, `%`, `(`,
non-ASCII...), list prefixes use `%20` (never `+`), and `URL()`/signed URLs escape each key segment.
`List` prefixes are not validated: `LocalDisk`/`MemoryDisk` trim `/` from both ends of the prefix and
then match by plain string prefix; `S3Disk` trims only the leading `/`.

#### Upgrade notes (feedback #3)

- Keys with `..`/`.`/empty segments or `\` used to be silently cleaned; they now fail with `ErrInvalidPath`.
- Signed URLs use a new v2 MAC bound to disk name and method; URLs signed before the upgrade no
  longer verify (they are short-lived, re-issue them). `TemporaryURL` for a named local/memory disk
  must be verified with `VerifySignedURLFor(diskName, ...)`.
- `S3Disk.PutWithMeta` uploads bytes with an explicit `Content-Type` header (or auto-detects via `http.DetectContentType` when `contentType == ""`).

### `S3Config`

```go
type S3Config struct {
    Endpoint        string // e.g. "https://s3.us-east-1.amazonaws.com" or "http://127.0.0.1:9000"
    Region          string // e.g. "us-east-1" or "auto"; "" = "us-east-1"
    Bucket          string
    AccessKeyID     string
    SecretAccessKey string
    PublicBaseURL   string        // optional CDN/public base URL used by URL(key)
    HTTPClient      *http.Client  // default: &http.Client{Timeout: 30 * time.Second}
}
```

URLs are path-style: `<Endpoint>/<Bucket>/<key>`.

### Multipart uploads (`*lyn.UploadedFile`)

Endpoints annotated with `//lyn:route POST ...` accept `multipart/form-data` and bind `*lyn.UploadedFile` parameters by parameter name (or retrieve them from `ctx`). A missing field returns `400 Missing uploaded file "<name>"`. The whole request body is capped by `App.MaxUploadBytes` (default `lyn.DefaultMaxUploadBytes`, 32 MiB; negative = unlimited) and larger bodies get `413 {"error":"Upload too large"}`. The body is parsed lazily, the first time the handler (or generated binding code) asks for an uploaded file, so endpoints that never read uploads never buffer them. A file up to `App.UploadMemoryLimit` (default `lyn.DefaultUploadMemoryLimit`, 8 MiB per file; negative = keep every file on disk) is read into `Data`. A larger file is streamed to a temporary file and never loaded into memory: `Data` is `nil`, `Size` is set, and `Open`, `Bytes`, `SaveTo` and `Hash` read it from disk (`Validate` and the MIME sniffing only look at the first 512 bytes). The parser itself keeps at most `UploadMemoryLimit` bytes of file content in RAM per request. Temporary files are removed when the request ends, also when the handler fails or panics, so copy or `SaveTo` the content before returning. Parse/read failures return a generic `400` (details only when `App.Debug`). The `MIME` field is decided from the type the client declared and `http.DetectContentType` on the first 512 bytes: when the declared type is empty or `application/octet-stream`, the sniffed type is used; otherwise the sniffed type wins unless it is `text/plain` or `application/octet-stream` (content the sniffer can't identify), in which case the declared type is kept. Client file names are reduced to a safe base name (after the last `/` or `\`, control characters and leading/trailing dots removed, max 255 bytes, `upload.bin` when nothing remains):

```go
const DefaultMaxUploadMemory int64 = 32 << 20  // deprecated; see DefaultUploadMemoryLimit
const DefaultMaxUploadBytes int64 = 32 << 20   // default App.MaxUploadBytes (whole body)
const DefaultUploadMemoryLimit int64 = 8 << 20 // default App.UploadMemoryLimit (per file)

type UploadedFile struct {
    Name  string `json:"name"`
    MIME  string `json:"mime"`
    Size  int64  `json:"size"`
    Data  []byte `json:"-"` // nil when the file was spooled to disk
    Field string `json:"field,omitempty"`
    // unexported: temp-file source of spooled files
}

type UploadRules struct {
    MaxBytes          int64
    AllowedMIMEs      []string // exact or wildcard e.g. "image/*", "*/*"
    AllowedExtensions []string // case-insensitive, leading dot optional
    Field             string
}

func FakeUploadedFile(name string, data []byte, mime string) *UploadedFile
func UploadedFileFromHeader(field string, fh *multipart.FileHeader) (*UploadedFile, error)
func WithUploadedFiles(ctx context.Context, files map[string][]*UploadedFile) context.Context
func UploadedFileFromContext(ctx context.Context, field string) (*UploadedFile, bool)
func UploadedFilesFromContext(ctx context.Context, field string) []*UploadedFile

func (f *UploadedFile) IsValid() bool
func (f *UploadedFile) Extension() string // lowercased without leading dot (e.g. "png")
func (f *UploadedFile) Open() (multipart.File, error) // reader over Data or the temp file; Close it
func (f *UploadedFile) Bytes() ([]byte, error)        // Data, or the temp file read into memory
func (f *UploadedFile) SaveTo(path string) error      // streams to path (0644, parent dirs created)
func (f *UploadedFile) Contents() []byte  // like Bytes, nil on error; prefer Bytes/Open/SaveTo
func (f *UploadedFile) Hash() string      // lowercase SHA-256 hex digest (streamed; "" if unreadable)
func (f *UploadedFile) Validate(rules UploadRules) error // HTTP 422 *lyn.RpcError with field errors
```

### Reactive `lyn.Call` upload progress

When a 6th `progress` binding is destructured from `lyn.Call(...)`, `call.js` switches from `fetch`
to `XMLHttpRequest` with `xhr.upload.onprogress`, wraps a `File`/`Blob` in `FormData` under field
`"file"`, and updates `progress` from `0` to `100` reactively. A `File` is wrapped in `FormData` with
or without `progress`. See the [avatar use case](#let-users-upload-an-avatar-with-a-progress-bar)
for a complete page.
