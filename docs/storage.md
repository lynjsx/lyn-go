# `src/storage` & File Uploads

```go
import (
    "github.com/lynjsx/lyn-go/lyn"
    "github.com/lynjsx/lyn-go/src/storage"
)
```

Unified file/object storage abstraction supporting Local disk (path-traversal hardened), Memory/Fake disk, S3-compatible object storage (pure-Go AWS SigV4 for AWS S3, R2, MinIO, including presigned GET/PUT URLs and `PutWithMeta`), unified `TemporaryURL`, and first-class multipart `*lyn.UploadedFile` handling with reactive `lyn.Call` upload progress.

## Storage API (`src/storage`)

```go
var ErrInvalidPath = errors.New("storage: invalid path")
var ErrNotFound = errors.New("storage: object not found")

type Disk interface {
    Put(ctx context.Context, key string, data []byte) error
    Get(ctx context.Context, key string) ([]byte, error)
    Delete(ctx context.Context, key string) error
    Exists(ctx context.Context, key string) (bool, error)
    Size(ctx context.Context, key string) (int64, error)
    List(ctx context.Context, prefix string) ([]string, error)
    Copy(ctx context.Context, src, dst string) error
    Move(ctx context.Context, src, dst string) error
    URL(key string) string
}

func RegisterDisk(name string, d Disk) // name="default" replaces Default()
func Default() Disk
func DiskByName(name string) Disk

func NewLocalDisk(root, baseURL string) *LocalDisk
func NewMemoryDisk(baseURL string) *MemoryDisk
func Fake(name ...string) *MemoryDisk
func NewS3Disk(cfg S3Config) *S3Disk

// Signed & temporary URLs
func SetSigningKey(secret []byte)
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

### Streaming puts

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

### Key rules

Object keys are validated, never normalised. `ErrInvalidPath` is returned for empty keys, `.` / `..`
segments (`users/u1/../u2/secret.txt`), empty segments (`a//b`, trailing `/`), `\`, `?`, `#`, NUL and
other control characters. Names that merely contain dots (`..hidden`, `v1..2`) are fine; one leading
`/` is stripped. S3 object paths are encoded with SigV4 `UriEncode` per segment (spaces, `+`, `%`, `(`,
non-ASCII...), list prefixes use `%20` (never `+`), and `URL()`/signed URLs escape each key segment.

### Upgrade notes (feedback #3)

- Keys with `..`/`.`/empty segments or `\` used to be silently cleaned; they now fail with `ErrInvalidPath`.
- Signed URLs use a new v2 MAC bound to disk name and method; URLs signed before the upgrade no
  longer verify (they are short-lived, re-issue them). `TemporaryURL` for a named local/memory disk
  must be verified with `VerifySignedURLFor(diskName, ...)`.
- `S3Disk.PutWithMeta` uploads bytes with an explicit `Content-Type` header (or auto-detects via `http.DetectContentType` when `contentType == ""`).

## `S3Config`

```go
type S3Config struct {
    Endpoint        string // e.g. "https://s3.us-east-1.amazonaws.com" or "http://127.0.0.1:9000"
    Region          string // e.g. "us-east-1" or "auto"
    Bucket          string
    AccessKeyID     string
    SecretAccessKey string
    PublicBaseURL   string
    HTTPClient      *http.Client
}
```

## Multipart Uploads (`*lyn.UploadedFile`)

Endpoints annotated with `//lyn:route POST ...` accept `multipart/form-data` and bind `*lyn.UploadedFile` parameters by parameter name (or retrieve them from `ctx`). The whole request body is capped by `App.MaxUploadBytes` (default `lyn.DefaultMaxUploadBytes`, 32 MiB; negative = unlimited) and larger bodies get `413 {"error":"Upload too large"}`. The body is parsed lazily, the first time the handler (or generated binding code) asks for an uploaded file, so endpoints that never read uploads never buffer them. A file up to `App.UploadMemoryLimit` (default `lyn.DefaultUploadMemoryLimit`, 8 MiB per file; negative = keep every file on disk) is read into `Data`. A larger file is streamed to a temporary file and never loaded into memory: `Data` is `nil`, `Size` is set, and `Open`, `Bytes`, `SaveTo` and `Hash` read it from disk (`Validate` and the MIME sniffing only look at the first 512 bytes). The parser itself keeps at most `UploadMemoryLimit` bytes of file content in RAM per request. Temporary files are removed when the request ends, also when the handler fails or panics, so copy or `SaveTo` the content before returning. Parse/read failures return a generic `400` (details only when `App.Debug`). Client file names are reduced to a safe base name (after the last `/` or `\`, control characters and leading/trailing dots removed, max 255 bytes, `upload.bin` when nothing remains):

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

## Upload Endpoint + Reactive `lyn.Call` Progress Example

Server endpoint (`ui/api/upload.lyng`):

```go
//lyn:route POST /api/avatars
func UploadAvatar(ctx context.Context, file *lyn.UploadedFile) (any, error) {
    if err := file.Validate(lyn.UploadRules{
        MaxBytes:          5 << 20,
        AllowedMIMEs:      []string{"image/*"},
        AllowedExtensions: []string{"png", "jpg", "jpeg", "webp"},
    }); err != nil {
        return nil, err
    }
    data, err := file.Bytes() // in memory (≤ 5 MiB here) or read from the temp file
    if err != nil {
        return nil, err
    }
    key := "avatars/" + file.Hash()[:16] + "." + file.Extension()
    if err := storage.Default().Put(ctx, key, data); err != nil {
        return nil, err
    }
    url, err := storage.TemporaryURL(ctx, "default", key, 15*time.Minute)
    return map[string]any{"key": key, "url": url}, err
}
```

Reactive browser uploader with live 0–100% XHR progress (`.lyng` component):

```go
func AvatarUploader() lyn.Node {
    res, status, errMsg, loading, upload, progress := lyn.Call[map[string]any](
        "/api/avatars",
        lyn.CallMethod("POST"),
        lyn.CallLazy(true),
    )
    return (
        <div>
            <input type="file" onChange={(e) => upload(e.target.files[0])} />
            {loading ? <p>Uploading: {progress}%</p> : nil}
            {errMsg != "" ? <p class="error">{errMsg}</p> : nil}
            {status == "success" ? <p>Uploaded!</p> : nil}
        </div>
    )
}
```

When a 6th `progress` binding is destructured from `lyn.Call(...)`, `call.js` automatically switches from `fetch` to `XMLHttpRequest` with `xhr.upload.onprogress`, wraps a `File`/`Blob` in `FormData` under field `"file"`, and updates `progress` from `0` to `100` reactively.
