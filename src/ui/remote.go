package ui

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/lynjsx/lyn-go/internal/source"
)

// The Online Explorer of Lyn Studio: components shared in a GitHub repository (default lynjsx/go-components),
// listed from its registry.json or, without one, from its folders (components/<Category>/<Name>/{component,
// demo,docs,faq,preview}/...). Every file is read at one commit, and an install records that commit and the
// file's sha256 in lyn-ui.lock.json, as in every Lyn port.

// LockFile is the file in the project folder that records what was installed from where.
const LockFile = "lyn-ui.lock.json"

const (
	remoteCacheTTL  = 5 * time.Minute
	remoteCommitTTL = time.Minute
	remoteMaxBytes  = 5 << 20
)

// RemoteEntry is one component of a remote listing.
type RemoteEntry struct {
	Name          string   `json:"name"`
	Version       string   `json:"version"`
	Description   string   `json:"description"`
	Category      string   `json:"category"`
	Author        string   `json:"author"`
	Website       *string  `json:"website"`
	ContributedAt string   `json:"contributedAt"`
	Tags          []string `json:"tags"`
	File          string   `json:"file"`
	Demo          *string  `json:"demo"`
	Docs          *string  `json:"docs"`
	FAQ           *string  `json:"faq"`
	Image         *string  `json:"image"`
	ImageURL      *string  `json:"imageUrl"`
	Kind          string   `json:"kind"` // lyn or bundle
	Installed     bool     `json:"installed"`
}

// RemoteListing is what a repository offers, read at Commit.
type RemoteListing struct {
	Repo       string        `json:"repo"`
	Branch     string        `json:"branch"`
	Commit     *string       `json:"commit"`
	Source     string        `json:"source"` // registry.json, github-tree or github (nothing found)
	Empty      bool          `json:"empty"`
	Cached     bool          `json:"cached"`
	Categories []string      `json:"categories"`
	Tags       []string      `json:"tags"`
	Items      []RemoteEntry `json:"items"`
}

// RemotePreview is one remote file's content, read at Commit.
type RemotePreview struct {
	File   string         `json:"file"`
	Kind   string         `json:"kind"` // lyn, markdown or bundle
	Source string         `json:"source"`
	Bundle map[string]any `json:"bundle"`
	Repo   string         `json:"repo"`
	Branch string         `json:"branch"`
	Commit string         `json:"commit"`
	URL    string         `json:"url"`
	SHA256 string         `json:"sha256"`
}

// RemoteInstall says what InstallRemotePinned wrote.
type RemoteInstall struct {
	Path         string `json:"-"` // as on this machine: the lock file has it relative to the project, as its key
	Repo         string `json:"repo"`
	Branch       string `json:"branch"`
	Commit       string `json:"commit"`
	File         string `json:"file"`
	URL          string `json:"url"`
	SourceSHA256 string `json:"sourceSha256"`
	SHA256       string `json:"sha256"`
	InstalledAt  string `json:"installedAt"`
	LockFile     string `json:"-"`
}

// RemoteFetcher replaces the HTTP GET of the registry (tests): it returns the status and body of url.
var RemoteFetcher func(url string) (int, []byte, error)

var (
	commitMu    sync.Mutex
	commitCache = map[string]struct {
		sha string
		at  time.Time
	}{}
	reCommitSHA = regexp.MustCompile(`^(?i:[0-9a-f]{40}|[0-9a-f]{64})$`)
	reImageFile = regexp.MustCompile(`(?i)\.(svg|png|jpe?g|webp)$`)
	reGrouped   = regexp.MustCompile(`^components/([A-Za-z0-9_-]+)/([A-Za-z0-9_-]+)/(component|demo|docs|faq|preview)/(.+)$`)
	reFlat      = regexp.MustCompile(`^(?:components/)?([A-Za-z0-9_-]+)/(component|demo|docs|faq|preview)/(.+)$`)
)

// ResetRemote forgets the resolved commits (tests).
func ResetRemote() {
	commitMu.Lock()
	commitCache = map[string]struct {
		sha string
		at  time.Time
	}{}
	commitMu.Unlock()
}

func safeRemotePath(file string) bool {
	return file != "" && !strings.HasPrefix(file, "/") && !strings.Contains(file, "..") && !strings.Contains(file, `\`) &&
		!strings.ContainsAny(file, "\x00\r\n")
}

// IsRemoteComponentFile reports whether file may be installed: a .lyng component or a .lyn-ui.json bundle.
func IsRemoteComponentFile(file string) bool {
	return safeRemotePath(file) && (source.Is(file) || strings.HasSuffix(file, ".lyn-ui.json"))
}

func isRemoteAssetFile(file string) bool {
	return IsRemoteComponentFile(file) || (safeRemotePath(file) && strings.HasSuffix(file, ".md"))
}

func isRemoteImageFile(file string) bool {
	return safeRemotePath(file) && reImageFile.MatchString(file)
}

func rawURL(repo, ref, file string) string {
	parts := strings.Split(file, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return "https://raw.githubusercontent.com/" + repo + "/" + ref + "/" + strings.Join(parts, "/")
}

// fetchGitHub GETs a raw.githubusercontent.com or api.github.com URL without following redirects (a file and
// its commit come from GitHub itself or not at all), retrying 502-504 twice.
func fetchGitHub(ctx context.Context, u string) (int, []byte, error) {
	if !strings.HasPrefix(u, "https://raw.githubusercontent.com/") && !strings.HasPrefix(u, "https://api.github.com/") {
		return 0, nil, fmt.Errorf("ui: refusing to fetch %s", u)
	}
	if RemoteFetcher != nil {
		return RemoteFetcher(u)
	}
	client := *HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	status, body := 503, []byte(nil)
	for attempt := 1; attempt <= 3; attempt++ {
		if attempt > 1 {
			time.Sleep(time.Duration(150*(attempt-1)) * time.Millisecond)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("User-Agent", "lyn-studio")
		req.Header.Set("Accept", "application/vnd.github+json")
		resp, err := client.Do(req)
		if err != nil {
			if attempt == 3 || ctx.Err() != nil {
				return 0, nil, fmt.Errorf("ui: failed to fetch %s: %w", u, err)
			}
			continue
		}
		body, err = io.ReadAll(io.LimitReader(resp.Body, remoteMaxBytes+1))
		resp.Body.Close()
		if err != nil {
			return 0, nil, err
		}
		if len(body) > remoteMaxBytes {
			return 0, nil, fmt.Errorf("ui: %s is larger than %d bytes", u, remoteMaxBytes)
		}
		status = resp.StatusCode
		if status < 502 || status > 504 {
			return status, body, nil
		}
	}
	return status, body, nil
}

// ResolveCommit returns the commit SHA branch points at in repo (a SHA is returned as it is), or "" when there
// is no such branch or the repository has no commits.
func ResolveCommit(ctx context.Context, repo, branch string) (string, error) {
	repo, branch, err := validateRemoteCoords(repo, branch)
	if err != nil {
		return "", err
	}
	if reCommitSHA.MatchString(branch) {
		return strings.ToLower(branch), nil
	}
	key := repo + "@" + branch
	commitMu.Lock()
	if c, ok := commitCache[key]; ok && time.Since(c.at) < remoteCommitTTL {
		commitMu.Unlock()
		return c.sha, nil
	}
	commitMu.Unlock()
	status, body, err := fetchGitHub(ctx, "https://api.github.com/repos/"+repo+"/commits/"+branch)
	if err != nil {
		return "", err
	}
	switch status {
	case 404, 409, 422: // no such repository or branch; an empty repository; no commit for that name
		return "", nil
	case 301, 302, 307, 308:
		return "", fmt.Errorf("ui: %s has moved on GitHub: use its current owner/name", repo)
	}
	var payload struct {
		SHA string `json:"sha"`
	}
	if status != 200 || json.Unmarshal(body, &payload) != nil || !reCommitSHA.MatchString(payload.SHA) {
		// Not falling back to the branch name: then nothing would say which code was installed
		return "", fmt.Errorf("ui: could not resolve %s@%s to a commit (%s)", repo, branch, refused(status))
	}
	sha := strings.ToLower(payload.SHA)
	commitMu.Lock()
	commitCache[key] = struct {
		sha string
		at  time.Time
	}{sha, time.Now()}
	commitMu.Unlock()
	return sha, nil
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func httpURL(s string) *string {
	s = strings.TrimSpace(s)
	if u, err := url.Parse(s); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		return &s
	}
	return nil
}

func componentBase(file string) string {
	base := filepath.Base(file)
	if strings.HasSuffix(base, ".lyn-ui.json") {
		return strings.TrimSuffix(base, ".lyn-ui.json")
	}
	return strings.TrimSuffix(base, filepath.Ext(base))
}

func kindOf(file string) string {
	if strings.HasSuffix(file, ".lyn-ui.json") {
		return "bundle"
	}
	return "lyn"
}

// ListRemoteRegistry lists the components of repo at branch. With cacheDir, a listing is reused for five
// minutes unless refresh is set.
func ListRemoteRegistry(ctx context.Context, repo, branch, cacheDir string, refresh bool) (*RemoteListing, error) {
	repo, branch, err := validateRemoteCoords(repo, branch)
	if err != nil {
		return nil, err
	}
	cacheFile := ""
	if cacheDir != "" {
		sum := sha256.Sum256([]byte(repo + "@" + branch))
		cacheFile = filepath.Join(cacheDir, "remote-ui-"+hex.EncodeToString(sum[:])+".json")
		if fi, err := os.Stat(cacheFile); err == nil && !refresh && time.Since(fi.ModTime()) < remoteCacheTTL {
			var cached RemoteListing
			if b, err := os.ReadFile(cacheFile); err == nil && json.Unmarshal(b, &cached) == nil && cached.Items != nil {
				cached.Cached = true
				return &cached, nil
			}
		}
	}
	res, err := listRemote(ctx, repo, branch)
	if err != nil {
		return nil, err
	}
	if cacheFile != "" {
		if b, err := json.Marshal(res); err == nil {
			_ = os.MkdirAll(filepath.Dir(cacheFile), 0o755)
			_ = os.WriteFile(cacheFile, b, 0o644)
		}
	}
	return res, nil
}

func listRemote(ctx context.Context, repo, branch string) (*RemoteListing, error) {
	commit, err := ResolveCommit(ctx, repo, branch)
	if err != nil {
		return nil, err
	}
	if commit == "" {
		return finalizeListing(repo, branch, "github", nil, ""), nil
	}
	owner, _, _ := strings.Cut(repo, "/")

	// 1. registry.json: {"components": [...]}, {"items": [...]} or a list
	if status, body, err := fetchGitHub(ctx, rawURL(repo, commit, "registry.json")); err == nil && status == 200 {
		var raw []map[string]any
		var wrapped struct {
			Components []map[string]any `json:"components"`
			Items      []map[string]any `json:"items"`
		}
		if json.Unmarshal(body, &raw) != nil {
			if json.Unmarshal(body, &wrapped) == nil {
				raw = append(wrapped.Components, wrapped.Items...)
			}
		}
		if raw != nil || json.Valid(body) {
			items := []RemoteEntry{}
			for _, e := range raw {
				str := func(k string) string { s, _ := e[k].(string); return s }
				file := strings.TrimLeft(str("file"), "/")
				if !IsRemoteComponentFile(file) {
					continue
				}
				asset := func(k string) *string {
					f := strings.TrimLeft(str(k), "/")
					if isRemoteAssetFile(f) {
						return &f
					}
					return nil
				}
				contrib, _ := e["contributor"].(map[string]any)
				cstr := func(k string) string { s, _ := contrib[k].(string); return s }
				author := firstNonEmpty(cstr("name"), str("author"), owner)
				var image, imageURL *string
				if img := strings.TrimLeft(str("image"), "/"); isRemoteImageFile(img) {
					u := rawURL(repo, commit, img)
					image, imageURL = &img, &u
				}
				tags := []string{}
				if list, ok := e["tags"].([]any); ok {
					for _, t := range list {
						tags = append(tags, fmt.Sprint(t))
					}
				}
				items = append(items, RemoteEntry{
					Name:          firstNonEmpty(str("name"), componentBase(file)),
					Version:       firstNonEmpty(str("version"), "1.0.0"),
					Description:   str("description"),
					Category:      firstNonEmpty(str("category"), "General"),
					Author:        author,
					Website:       httpURL(firstNonEmpty(cstr("website"), str("website"))),
					ContributedAt: firstNonEmpty(cstr("date"), str("contributedAt"), str("date")),
					Tags:          tags,
					File:          file,
					Demo:          asset("demo"),
					Docs:          asset("docs"),
					FAQ:           asset("faq"),
					Image:         image,
					ImageURL:      imageURL,
					Kind:          kindOf(file),
				})
			}
			return finalizeListing(repo, branch, "registry.json", items, commit), nil
		}
	}

	// 2. The repository's folders
	status, body, err := fetchGitHub(ctx, "https://api.github.com/repos/"+repo+"/git/trees/"+commit+"?recursive=1")
	if err != nil {
		return nil, err
	}
	if status == 404 || status == 409 {
		return finalizeListing(repo, branch, "github", nil, commit), nil
	}
	if status != 200 {
		return nil, fmt.Errorf("ui: could not query GitHub repository %s (%s)", repo, refused(status))
	}
	var tree struct {
		Tree []struct {
			Path string `json:"path"`
			Type string `json:"type"`
		} `json:"tree"`
	}
	if err := json.Unmarshal(body, &tree); err != nil {
		// (an empty listing would say that the repository has no components, and be kept for minutes)
		return nil, fmt.Errorf("ui: GitHub's list of the files in %s is not JSON: %w", repo, err)
	}
	type group struct {
		name, category               string
		file, demo, docs, faq, image *string
	}
	groups := map[string]*group{}
	var order []string
	var standalone []string
	put := func(key, name, category, section, path string) {
		g := groups[key]
		if g == nil {
			g = &group{name: name, category: category}
			groups[key] = g
			order = append(order, key)
		}
		p := path
		switch {
		case section == "component" && IsRemoteComponentFile(path) && g.file == nil:
			g.file = &p
		case section == "demo" && isRemoteAssetFile(path) && g.demo == nil:
			g.demo = &p
		case section == "docs" && isRemoteAssetFile(path) && g.docs == nil:
			g.docs = &p
		case section == "faq" && isRemoteAssetFile(path) && g.faq == nil:
			g.faq = &p
		case section == "preview" && isRemoteImageFile(path) && g.image == nil:
			g.image = &p
		}
	}
	for _, node := range tree.Tree {
		if node.Type != "blob" {
			continue
		}
		if m := reGrouped.FindStringSubmatch(node.Path); m != nil {
			category := titleWords(m[1])
			put(category+"/"+m[2], m[2], category, m[3], node.Path)
			continue
		}
		if m := reFlat.FindStringSubmatch(node.Path); m != nil {
			put(m[1], m[1], "Components", m[2], node.Path)
			continue
		}
		if IsRemoteComponentFile(node.Path) {
			standalone = append(standalone, node.Path)
		}
	}
	owner = strings.Split(repo, "/")[0]
	items := []RemoteEntry{}
	for _, key := range order {
		g := groups[key]
		if g.file == nil {
			continue
		}
		tags := []string{strings.ToLower(g.category), kindOf(*g.file)}
		if g.demo != nil {
			tags = append(tags, "demo")
		}
		if g.docs != nil {
			tags = append(tags, "docs")
		}
		if g.faq != nil {
			tags = append(tags, "faq")
		}
		var imageURL *string
		if g.image != nil {
			u := rawURL(repo, commit, *g.image)
			imageURL = &u
		}
		site := "https://github.com/" + owner
		items = append(items, RemoteEntry{
			Name: g.name, Version: "1.0.0", Description: "Component package from " + repo, Category: g.category,
			Author: owner, Website: &site, Tags: uniqueStrings(tags), File: *g.file, Demo: g.demo, Docs: g.docs,
			FAQ: g.faq, Image: g.image, ImageURL: imageURL, Kind: kindOf(*g.file),
		})
	}
	for _, file := range standalone {
		category := "General"
		if dir := filepath.Dir(file); dir != "." && dir != "" {
			category = upperFirst(filepath.Base(dir))
		}
		items = append(items, RemoteEntry{
			Name: componentBase(file), Version: "1.0.0", Description: "Component from " + repo + " (" + file + ")",
			Category: category, Author: owner, Tags: []string{strings.ToLower(category), kindOf(file)}, File: file,
			Kind: kindOf(file),
		})
	}
	return finalizeListing(repo, branch, "github-tree", items, commit), nil
}

func titleWords(s string) string {
	words := strings.FieldsFunc(s, func(r rune) bool { return r == '-' || r == '_' })
	for i, w := range words {
		words[i] = upperFirst(w)
	}
	return strings.Join(words, " ")
}

func upperFirst(s string) string {
	_, n := utf8.DecodeRuneInString(s)
	return strings.ToUpper(s[:n]) + s[n:]
}

// refused explains an answer of GitHub that isn't the thing asked for.
func refused(status int) string {
	if status == 403 || status == 429 {
		return fmt.Sprintf("HTTP %d: GitHub answers a limited number of requests per hour; try again later", status)
	}
	return fmt.Sprintf("HTTP %d", status)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func finalizeListing(repo, branch, source string, items []RemoteEntry, commit string) *RemoteListing {
	if items == nil {
		items = []RemoteEntry{}
	}
	cats, tags := map[string]bool{}, map[string]bool{}
	for i := range items {
		if items[i].Tags == nil {
			items[i].Tags = []string{}
		}
		if items[i].Category != "" {
			cats[items[i].Category] = true
		}
		for _, t := range items[i].Tags {
			if t = strings.ToLower(strings.TrimSpace(t)); t != "" {
				tags[t] = true
			}
		}
	}
	keys := func(m map[string]bool) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	return &RemoteListing{
		Repo: repo, Branch: branch, Commit: strPtr(commit), Source: source, Empty: len(items) == 0,
		Categories: keys(cats), Tags: keys(tags), Items: items,
	}
}

// PreviewRemote reads one remote file (a component, demo, docs or FAQ) at the commit branch points to (branch
// may be a commit SHA).
func PreviewRemote(ctx context.Context, file, repo, branch string) (*RemotePreview, error) {
	repo, branch, err := validateRemoteCoords(repo, branch)
	if err != nil {
		return nil, err
	}
	file = strings.TrimLeft(file, "/")
	if !isRemoteAssetFile(file) {
		return nil, fmt.Errorf("ui: invalid remote component file path %q", file)
	}
	commit, err := ResolveCommit(ctx, repo, branch)
	if err != nil {
		return nil, err
	}
	if commit == "" {
		return nil, fmt.Errorf("ui: %s has no branch or commit %q", repo, branch)
	}
	u := rawURL(repo, commit, file)
	status, body, err := fetchGitHub(ctx, u)
	if err != nil {
		return nil, err
	}
	if status >= 500 {
		// The raw CDN failed: try the contents API
		parts := strings.Split(file, "/")
		for i, p := range parts {
			parts[i] = url.PathEscape(p)
		}
		if s, b, err := fetchGitHub(ctx, "https://api.github.com/repos/"+repo+"/contents/"+strings.Join(parts, "/")+"?ref="+url.QueryEscape(commit)); err == nil && s == 200 {
			var payload struct {
				Content string `json:"content"`
			}
			if json.Unmarshal(b, &payload) == nil {
				if raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(payload.Content, "\n", "")); err == nil {
					status, body = 200, raw
				}
			}
		}
	}
	if status != 200 {
		return nil, fmt.Errorf("ui: could not fetch %s from %s (%s)", file, repo, refused(status))
	}
	sum := sha256.Sum256(body)
	p := &RemotePreview{File: file, Source: string(body), Repo: repo, Branch: branch, Commit: commit, URL: u, SHA256: hex.EncodeToString(sum[:])}
	switch {
	case strings.HasSuffix(file, ".lyn-ui.json"):
		p.Kind = "bundle"
		var b map[string]any
		if json.Unmarshal(body, &b) == nil {
			p.Bundle = b
			if s, ok := b["source"].(string); ok {
				p.Source = s
			}
		}
	case strings.HasSuffix(file, ".md"):
		p.Kind = "markdown"
	default:
		p.Kind = "lyn"
	}
	return p, nil
}

// lockFileMu guards the lock file from the moment it is read until it is written.
var lockFileMu sync.Mutex

var rePackageLine = regexp.MustCompile(`(?m)^package\s+[A-Za-z_][A-Za-z0-9_]*`)

// InstallRemotePinned installs a remote component (a .lyng file or a .lyn-ui.json bundle) into destDir, read
// at commit when given (40 or 64 hex digits) or else where branch points now. Its package line becomes
// destDir's package. The project's lyn-ui.lock.json records the repository, commit and hashes; when the lock
// already has the file at that commit with another hash, nothing is written (the download was changed).
func InstallRemotePinned(ctx context.Context, file, destDir, repo, branch, commit string, force bool) (*RemoteInstall, error) {
	file = strings.TrimLeft(file, "/")
	if !IsRemoteComponentFile(file) {
		return nil, fmt.Errorf("ui: only .lyng, .lgo or .lyn-ui.json component files can be installed: %q", file)
	}
	if commit != "" && !reCommitSHA.MatchString(commit) {
		return nil, fmt.Errorf("ui: not a commit SHA: %q", commit)
	}
	ref := branch
	if commit != "" {
		ref = commit
	}
	preview, err := PreviewRemote(ctx, file, repo, ref)
	if err != nil {
		return nil, err
	}
	if commit != "" {
		if _, preview.Branch, err = validateRemoteCoords(repo, branch); err != nil {
			return nil, err
		}
	}
	lockPath := filepath.Join(projectRoot(destDir), LockFile)
	lockFileMu.Lock() // two installs at once must both end up in it
	defer lockFileMu.Unlock()
	lock, err := readLock(lockPath)
	if err != nil {
		return nil, err
	}
	for _, e := range lock.Components {
		if e.Repo == preview.Repo && e.File == file && e.Commit == preview.Commit && e.SourceSHA256 != preview.SHA256 {
			return nil, fmt.Errorf("ui: %s from %s@%s doesn't match the sha256 in %s: the download was changed on the way, nothing was installed", file, preview.Repo, preview.Commit, lockPath)
		}
	}
	name, src := componentBase(file), preview.Source
	if preview.Kind == "bundle" {
		if n, ok := preview.Bundle["name"].(string); ok && n != "" {
			name = n
		}
		var b Bundle
		if raw, err := json.Marshal(preview.Bundle["requires"]); err == nil {
			_ = json.Unmarshal(raw, &b.Requires)
		}
		if err := checkRequires(name, b.Requires, destDir); err != nil {
			return nil, err
		}
	}
	path, err := InstallSource(name, src, destDir, force)
	if err != nil {
		return nil, err
	}
	written, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(written)
	inst := &RemoteInstall{
		Path: path, Repo: preview.Repo, Branch: preview.Branch, Commit: preview.Commit, File: file, URL: preview.URL,
		SourceSHA256: preview.SHA256, SHA256: hex.EncodeToString(sum[:]),
		InstalledAt: time.Now().UTC().Format("2006-01-02T15:04:05Z"), LockFile: lockPath,
	}
	key := path
	if abs, err := filepath.Abs(filepath.Dir(lockPath)); err == nil {
		if pabs, err := filepath.Abs(path); err == nil {
			if rel, err := filepath.Rel(abs, pabs); err == nil && !strings.HasPrefix(rel, "..") {
				key = filepath.ToSlash(rel)
			}
		}
	}
	lock.Components[key] = *inst
	b, _ := json.MarshalIndent(lock, "", "    ")
	if err := os.WriteFile(lockPath, append(b, '\n'), 0o644); err != nil {
		return nil, fmt.Errorf("ui: installed %s, but could not write %s: %w", path, lockPath, err)
	}
	return inst, nil
}

type uiLock struct {
	LockfileVersion int                      `json:"lockfileVersion"`
	Components      map[string]RemoteInstall `json:"components"`
}

func readLock(path string) (*uiLock, error) {
	lock := &uiLock{LockfileVersion: 1, Components: map[string]RemoteInstall{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return lock, nil
	}
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(b, lock) != nil || lock.Components == nil {
		// Never overwrite a lock file we can't read: it is the record of what was installed
		return nil, fmt.Errorf("ui: %s is not a Lyn UI lock file", path)
	}
	return lock, nil
}

// isProject says whether dir has a lyn.json or go.mod of its own.
func isProject(dir string) bool {
	for _, marker := range []string{"lyn.json", "go.mod"} {
		if fi, err := os.Stat(filepath.Join(dir, marker)); err == nil && !fi.IsDir() {
			return true
		}
	}
	return false
}

// projectRoot is the nearest folder at or above dir with lyn.json or go.mod, else dir.
func projectRoot(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	for cur := abs; ; cur = filepath.Dir(cur) {
		if isProject(cur) {
			return cur
		}
		if filepath.Dir(cur) == cur {
			return abs
		}
	}
}
