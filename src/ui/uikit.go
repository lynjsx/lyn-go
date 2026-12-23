package ui

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/lynjsx/lyn-go/internal/source"
	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/compiler"
)

//go:embed components/*.lyng
var builtinComponentsFS embed.FS

// BundleSchema identifies portable `.lyn-ui.json` component bundles.
const BundleSchema = "lyn-ui/v1"

// DefaultRemoteRepo is the default GitHub repository searched by ListRemote/InstallRemote.
const DefaultRemoteRepo = "lynjsx/go-components"

// maxComponentBytes bounds a downloaded registry or component file.
const maxComponentBytes = 2 << 20

// HTTPClient may be replaced in tests to mock remote GitHub registry fetches.
var HTTPClient = &http.Client{Timeout: 10 * time.Second}

// CatalogEntry describes a built-in shareable UI component shipped with Lyn-Go.
type CatalogEntry struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Category    string   `json:"category"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	File        string   `json:"file"`
}

// Bundle is the portable `.lyn-ui.json` interchange format for sharing `.lyng` components.
type Bundle struct {
	Schema      string   `json:"schema"`
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description"`
	Author      string   `json:"author"`
	License     string   `json:"license"`
	Tags        []string `json:"tags"`
	Components  []string `json:"components"` // what the source defines
	Source      string   `json:"source"`
	Requires    []string `json:"requires,omitempty"` // the project's other components it uses: they must be there first
}

// RemoteItem describes a component advertised in a GitHub registry.json.
type RemoteItem struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Category    string   `json:"category"`
	Description string   `json:"description"`
	Author      string   `json:"author,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	File        string   `json:"file"`
}

var (
	reSafeCompName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)
	reSafeRepo     = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	reSafeBranch   = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	reSafeFile     = regexp.MustCompile(`^[A-Za-z0-9._ /-]+$`)
)

// Catalog returns all built-in shareable UI Kit components.
func Catalog() []CatalogEntry {
	return []CatalogEntry{
		{
			Name:        "DataTable",
			Version:     "1.1.0",
			Category:    "Data",
			Description: "Searchable, paginated data table with per-page selector.",
			Tags:        []string{"table", "search", "pagination"},
			File:        "components/DataTable.lyng",
		},
		{
			Name:        "Pagination",
			Version:     "1.1.0",
			Category:    "Navigation",
			Description: "First/Prev/Next/Last page bar with item range summary; optional baseURL turns it into ?page= links.",
			Tags:        []string{"pagination", "navigation"},
			File:        "components/Pagination.lyng",
		},
		{
			Name:        "Modal",
			Version:     "1.1.0",
			Category:    "Overlay",
			Description: "Accessible modal dialog with arbitrary children, backed by lyn.ZIndex(\"overlay\") and lyn.ZIndexNext(\"modal\").",
			Tags:        []string{"modal", "dialog", "zindex"},
			File:        "components/Modal.lyng",
		},
		{
			Name:        "CrudPanel",
			Version:     "1.0.1",
			Category:    "CRUD",
			Description: "Searchable inline Create/Edit/Delete management panel.",
			Tags:        []string{"crud", "form", "table"},
			File:        "components/CrudPanel.lyng",
		},
		{
			Name:        "VirtualList",
			Version:     "1.0.0",
			Category:    "Data",
			Description: "Windowed list for 10,000+ rows: renders only the visible rows plus overscan, with filter and row highlight.",
			Tags:        []string{"list", "virtual", "scroll", "performance", "search"},
			File:        "components/VirtualList.lyng",
		},
	}
}

// Source returns the embedded `.lyng` source of a built-in UI Kit component by name.
func Source(name string) (CatalogEntry, string, error) {
	want := strings.ToLower(strings.TrimSpace(name))
	for _, entry := range Catalog() {
		if strings.ToLower(entry.Name) == want {
			b, err := builtinComponentsFS.ReadFile(entry.File)
			if err != nil {
				return CatalogEntry{}, "", err
			}
			return entry, string(b), nil
		}
	}
	return CatalogEntry{}, "", fmt.Errorf("ui: unknown built-in component %q", name)
}

// InstallOptions tweaks how Add, Install and InstallRemote write into a project.
type InstallOptions struct {
	// Force overwrites an existing component file. Without it, installing over an existing
	// file fails (the file is never modified), so local edits can't be lost silently.
	Force bool
}

func forceInstall(opts []InstallOptions) bool {
	for _, o := range opts {
		if o.Force {
			return true
		}
	}
	return false
}

// ComponentsDir is the components folder of the project in projectDir: lyn.json's "components", default
// ui/components.
func ComponentsDir(projectDir string) string {
	cfg, _ := lyn.ReadProjectConfig(filepath.Join(projectDir, "lyn.json"))
	app := &lyn.App{BaseDir: projectDir, Config: cfg}
	return app.ComponentsDir()
}

// PackageOf is the Go package of the .lyng files in dir: its folder name as an identifier ("components").
func PackageOf(dir string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(filepath.Base(filepath.Clean(dir))) {
		if (r >= 'a' && r <= 'z') || r == '_' || (b.Len() > 0 && r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "components"
	}
	return b.String()
}

// ComponentFile is the file a component named name is installed as: data_table.lyng for DataTable.
func ComponentFile(name string) string { return toSnakeName(name) + source.Lyng }

// Installed reports whether dir has the file of a component named name: data_table.lyng or data_table.lgo.
func Installed(dir, name string) bool {
	return source.Existing(filepath.Join(dir, ComponentFile(name))) != ""
}

func validateAndWriteComponent(name, src, projectDir string, force bool) (string, error) {
	return InstallSource(name, src, ComponentsDir(projectDir), force)
}

// InstallSource writes the .lyng source of a component named name into destDir, after giving it destDir's
// package and checking that it compiles. An existing file is replaced only with force.
func InstallSource(name, src, destDir string, force bool) (string, error) {
	if !reSafeCompName.MatchString(name) {
		return "", fmt.Errorf("ui: invalid component name %q", name)
	}
	pkg := PackageOf(destDir)
	if rePackageLine.MatchString(src) {
		src = rePackageLine.ReplaceAllLiteralString(src, "package "+pkg)
	} else {
		src = "package " + pkg + "\n\n" + src
	}
	cfg, _ := lyn.ReadProjectConfig(filepath.Join(projectRoot(destDir), "lyn.json"))
	fileName := toSnakeName(name) + cfg.FileExt()
	// Compile-check before touching user disk
	if _, err := compiler.CompileSingleFile(fileName, pkg, src); err != nil {
		return "", fmt.Errorf("ui: component %q failed compilation: %w", name, err)
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", err
	}
	dest := filepath.Join(destDir, fileName)
	if there := source.Existing(dest); there != "" {
		dest = there // whichever ending it has: never a second file with the same component
	}
	if force {
		// Write a regular file even if a symbolic link took its place.
		if fi, err := os.Lstat(dest); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(dest); err != nil {
				return "", err
			}
		}
	}
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if force {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	f, err := os.OpenFile(dest, flags, 0o644)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("ui: %s already exists (use --force to overwrite it)", dest)
		}
		return "", err
	}
	_, werr := f.WriteString(src)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return "", werr
	}
	return dest, nil
}

// AddTo installs a built-in UI Kit component into destDir.
func AddTo(name, destDir string, force bool) (string, error) {
	entry, src, err := Source(name)
	if err != nil {
		return "", err
	}
	return InstallSource(entry.Name, src, destDir, force)
}

// InstallBundleJSON verifies a .lyn-ui.json bundle given as JSON text and installs it into destDir.
func InstallBundleJSON(raw []byte, destDir string, force bool) (string, error) {
	var b Bundle
	if err := json.Unmarshal(raw, &b); err != nil {
		return "", fmt.Errorf("ui: invalid bundle JSON: %w", err)
	}
	if b.Schema != BundleSchema {
		return "", fmt.Errorf("ui: unsupported bundle schema %q (expected %q)", b.Schema, BundleSchema)
	}
	if strings.TrimSpace(b.Source) == "" {
		return "", fmt.Errorf("ui: bundle %q contains empty source", b.Name)
	}
	if err := checkRequires(b.Name, b.Requires, destDir); err != nil {
		return "", err
	}
	return InstallSource(b.Name, b.Source, destDir, force)
}

// checkRequires refuses a component that uses others which destDir's project doesn't have: the app wouldn't build
// with it.
func checkRequires(name string, requires []string, destDir string) error {
	if len(requires) == 0 {
		return nil
	}
	missing := []string{}
	have := map[string]bool{}
	if res, _ := compiler.CompileProject(projectRoot(destDir), false); res != nil {
		for _, u := range res.Units {
			for _, c := range u.Components {
				have[c.Name] = true
			}
		}
	}
	for _, r := range requires {
		if !have[r] {
			missing = append(missing, r)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("ui: %s needs %s, which this project doesn't have: install that first", name, strings.Join(missing, ", "))
	}
	return nil
}

// ExportBundle packages a .lyng component as a bundle after checking that it compiles. Empty fields of meta
// get the file's name, version 1.0.0, the license MIT and the tag lyn-ui. The components of its project that it
// uses are named in Requires.
func ExportBundle(componentPath string, meta Bundle) (*Bundle, error) {
	raw, err := os.ReadFile(componentPath)
	if err != nil {
		return nil, err
	}
	src := string(raw)
	base := strings.TrimSuffix(filepath.Base(componentPath), filepath.Ext(componentPath))
	name := meta.Name
	if name == "" {
		name = base
	}
	if !reSafeCompName.MatchString(name) {
		return nil, fmt.Errorf("ui: invalid component name %q", name)
	}
	compiled, err := compiler.CompileSingleFile(filepath.Base(componentPath), "components", src)
	if err != nil {
		return nil, fmt.Errorf("ui: export blocked by compile error: %w", err)
	}
	b := meta
	b.Schema, b.Name, b.Source, b.Components = BundleSchema, name, src, nil
	for _, c := range compiled.Unit.Components {
		b.Components = append(b.Components, c.Name)
	}
	if b.Components == nil {
		return nil, fmt.Errorf("ui: there is no component in %s", filepath.Base(componentPath))
	}
	if b.Version == "" {
		b.Version = "1.0.0"
	}
	if b.License == "" {
		b.License = "MIT"
	}
	if b.Description == "" {
		b.Description = "Shareable Lyn UI component (" + name + ")"
	}
	if b.Tags == nil {
		b.Tags = []string{"lyn-ui"}
	}
	if root := projectRoot(filepath.Dir(componentPath)); isProject(root) {
		if res, _ := compiler.CompileProject(root, false); res != nil {
			b.Requires = res.ComponentsUsedBy(componentPath)
		}
	}
	return &b, nil
}

// Add installs a built-in UI Kit component into the project's components folder (lyn.json's "components",
// default ui/components).
// An existing file is only replaced when InstallOptions{Force: true} is passed.
func Add(name, projectDir string, opts ...InstallOptions) (string, error) {
	entry, src, err := Source(name)
	if err != nil {
		return "", err
	}
	return validateAndWriteComponent(entry.Name, src, projectDir, forceInstall(opts))
}

// Export packages a `.lyng` component into a portable `.lyn-ui.json` bundle after verifying it compiles.
func Export(componentPath, outPath string) error {
	bundle, err := ExportBundle(componentPath, Bundle{})
	if err != nil {
		return err
	}
	data, _ := json.MarshalIndent(bundle, "", "  ") // a struct of plain strings always marshals
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}
	return os.WriteFile(outPath, data, 0o644)
}

// Install verifies and installs a `.lyn-ui.json` bundle into the project's components folder (lyn.json's
// "components", default ui/components).
// An existing file is only replaced when InstallOptions{Force: true} is passed.
func Install(bundlePath, projectDir string, opts ...InstallOptions) (string, error) {
	raw, err := os.ReadFile(bundlePath)
	if err != nil {
		return "", err
	}
	return InstallBundleJSON(raw, ComponentsDir(projectDir), forceInstall(opts))
}

// ListRemote fetches `registry.json` from a GitHub HTTPS component repository (default `lynjsx/go-components`).
func ListRemote(ctx context.Context, repo, branch string) ([]RemoteItem, error) {
	repo, branch, err := validateRemoteCoords(repo, branch)
	if err != nil {
		return nil, err
	}
	url := fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/registry.json", repo, branch)
	body, err := fetchRemote(ctx, url)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Items []RemoteItem `json:"items"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("ui: invalid remote registry.json: %w", err)
	}
	return payload.Items, nil
}

// InstallRemote downloads a named component from a GitHub registry, verifies it compiles, and installs it.
// An existing file is only replaced when InstallOptions{Force: true} is passed.
func InstallRemote(ctx context.Context, repo, branch, name, projectDir string, opts ...InstallOptions) (string, error) {
	repo, branch, err := validateRemoteCoords(repo, branch)
	if err != nil {
		return "", err
	}
	items, err := ListRemote(ctx, repo, branch)
	if err != nil {
		return "", err
	}
	want := strings.ToLower(strings.TrimSpace(name))
	for _, it := range items {
		if strings.ToLower(it.Name) == want {
			clean := filepath.ToSlash(filepath.Clean(it.File))
			if clean == "." || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "..") || strings.Contains(clean, "/..") || !reSafeFile.MatchString(clean) {
				return "", fmt.Errorf("ui: unsafe remote file path %q", it.File)
			}
			url := fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s", repo, branch, strings.ReplaceAll(clean, " ", "%20"))
			srcBytes, err := fetchRemote(ctx, url)
			if err != nil {
				return "", err
			}
			return validateAndWriteComponent(it.Name, string(srcBytes), projectDir, forceInstall(opts))
		}
	}
	return "", fmt.Errorf("ui: remote component %q not found in %s@%s", name, repo, branch)
}

func validateRemoteCoords(repo, branch string) (string, string, error) {
	if strings.TrimSpace(repo) == "" {
		repo = DefaultRemoteRepo
	}
	if strings.TrimSpace(branch) == "" {
		branch = "main"
	}
	if !reSafeRepo.MatchString(repo) || strings.Contains(repo, "..") {
		return "", "", fmt.Errorf("ui: invalid GitHub repo %q", repo)
	}
	if !reSafeBranch.MatchString(branch) || strings.Contains(branch, "..") {
		return "", "", fmt.Errorf("ui: invalid branch %q", branch)
	}
	return repo, branch, nil
}

func fetchRemote(ctx context.Context, url string) ([]byte, error) {
	if !strings.HasPrefix(url, "https://raw.githubusercontent.com/") {
		return nil, fmt.Errorf("ui: remote URL must use GitHub HTTPS")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	client := *HTTPClient
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if r.URL.Scheme != "https" || r.URL.Host != "raw.githubusercontent.com" {
			return fmt.Errorf("ui: refusing a redirect to %s://%s", r.URL.Scheme, r.URL.Host)
		}
		if len(via) >= 5 {
			return errors.New("ui: too many redirects")
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ui: remote fetch %s returned HTTP %d", url, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxComponentBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxComponentBytes {
		return nil, fmt.Errorf("ui: %s is larger than %d MiB", url, maxComponentBytes>>20)
	}
	return body, nil
}

func toSnakeName(s string) string {
	var b strings.Builder
	for i, r := range s {
		if r >= 'A' && r <= 'Z' {
			if i > 0 && s[i-1] != '_' && s[i-1] != '-' {
				b.WriteByte('_')
			}
			b.WriteRune(r + ('a' - 'A'))
		} else if r == '-' {
			b.WriteByte('_')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
