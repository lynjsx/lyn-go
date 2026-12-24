// Package cachefolder deletes what `lyn clear` may delete. "cache" in lyn.json can name any folder, also one with the
// app or with somebody else's files in it: a folder that holds something of the app is refused, one named .lyn-cache goes
// whole, and of any other only the files that Lyn makes there. Links are removed, never followed.
package cachefolder

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/lynjsx/lyn-go/internal/source"
	"github.com/lynjsx/lyn-go/lyn"
)

// Name is the folder that `lyn serve` and the console commands use whatever "cache" says, and that "cache" defaults to.
const Name = ".lyn-cache"

// What Lyn names its files outside .lyn-cache: the list of online components, and what is in studio/ (see the package
// activity) and studio-demos/. gen/ and overlay.json are told by what is in them.
var (
	online = regexp.MustCompile(`^remote-ui-[0-9a-f]{64}\.json$`)
	kept   = regexp.MustCompile(`^(on\.json|schedule\.json|schedule\.lock|[0-9a-f]{12}\.tmp)$`)
	mail   = regexp.MustCompile(`^([0-9]{16}-[0-9a-f]{8}\.json|[0-9a-f]{12}\.tmp)$`)
	runs   = regexp.MustCompile(`^([0-9]{16}-[0-9a-f]{8}-[0-9a-f]{40}\.run|[0-9a-f]{40}\.lock)$`)
	demos  = regexp.MustCompile(`^[0-9a-f]{16}\.html$`)
)

// Result is what Clear did.
type Result struct {
	Removed int    // cache folders and generated files that are gone
	Stays   string // the cache folder, when it is still there because of files that aren't Lyn's; else ""
}

type clearing struct {
	Result
	stuck []string
}

// Clear deletes the cache folder of the app in root, the .lyn-cache folders and the Go files that Lyn generated below
// root. Not in node_modules, vendor and .git, nor in another project (a folder with a lyn.json of its own). With an error
// nothing was deleted, or not everything; it says which.
func Clear(root string) (Result, error) {
	c := &clearing{}
	root, err := filepath.Abs(root)
	if err == nil {
		root, err = filepath.EvalSymlinks(root)
	}
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return c.Result, nil
		}
		return c.Result, err
	}
	cfg, err := config(root)
	if err != nil {
		return c.Result, fmt.Errorf("%w: nothing was deleted", err)
	}

	folder := cfg.Cache
	if folder == "" {
		folder = Name
	}
	if !filepath.IsAbs(folder) {
		folder = filepath.Join(root, folder)
	}
	folders := []string{folder}
	var generated []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil: // (an unreadable folder)
			return nil
		case d.Name() == Name && p != root:
			if !slices.Contains(folders, p) {
				folders = append(folders, p)
			}
			if d.IsDir() {
				return filepath.SkipDir
			}
		case d.IsDir() && p != root && (slices.Contains([]string{"node_modules", "vendor", ".git"}, d.Name()) || exists(filepath.Join(p, "lyn.json"))):
			return filepath.SkipDir
		case d.Type().IsRegular() && source.IsGeneratedFile(p):
			generated = append(generated, p)
		}
		return nil
	})

	// All of them are looked at before the first is touched
	var real []string
	for i, f := range folders {
		written := fmt.Sprintf(`lyn.json's "cache" is %s`, oneLine(cfg.Cache))
		if i > 0 || cfg.Cache == "" {
			written = "the cache folder is " + oneLine(f)
		}
		r, err := filepath.EvalSymlinks(f)
		if errors.Is(err, fs.ErrNotExist) {
			r = ""
		} else if err != nil {
			return c.Result, fmt.Errorf("can't read the cache folder: %w: nothing was deleted", err)
		} else if held := heldBy(r, root, cfg); held != "" {
			return c.Result, fmt.Errorf("%s, which holds %s: nothing was deleted", written, held)
		} else if fi, err := os.Stat(r); err != nil || !fi.IsDir() {
			return c.Result, fmt.Errorf("%s, which isn't a folder: nothing was deleted", written)
		}
		real = append(real, r)
	}

	for i, r := range real {
		if r == "" {
			continue
		}
		if c.folder(r) {
			c.Removed++
		}
		// A link stays, and so does the folder it leads to
		if fi, err := os.Lstat(folders[i]); err == nil && fi.Mode()&fs.ModeSymlink == 0 {
			if c.removeIfEmpty(r); i == 0 && exists(r) {
				c.Stays = folders[i]
			}
		}
	}
	for _, p := range generated {
		if exists(p) && c.remove(p) { // (gen/ can be one of the folders walked above)
			c.Removed++
		}
	}
	if len(c.stuck) > 0 {
		return c.Result, fmt.Errorf("couldn't delete %s", oneLine(strings.Join(c.stuck, ", ")))
	}
	return c.Result, nil
}

// config reads root's lyn.json. A key with a value of the wrong type is as if it weren't there, as everywhere; a file that
// can't be read is an error, because it may name the database.
func config(root string) (lyn.ProjectConfig, error) {
	file := filepath.Join(root, "lyn.json")
	cfg, wrong := lyn.ReadProjectConfig(file)
	if wrong != nil {
		var keys map[string]any
		b, err := os.ReadFile(file)
		if err == nil {
			err = json.Unmarshal(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")), &keys)
		}
		if err != nil {
			return cfg, wrong
		}
	}
	return cfg, nil
}

func oneLine(s string) string { return strings.NewReplacer("\r", " ", "\n", " ").Replace(s) }

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// heldBy says what of the app is in folder, or is folder; "" when nothing is.
func heldBy(folder, root string, cfg lyn.ProjectConfig) string {
	if holds(folder, root) {
		return "the app itself"
	}
	var own []string
	for dir := range cfg.Sources {
		own = append(own, dir)
	}
	slices.Sort(own)
	if len(own) == 0 {
		own = []string{"ui"}
	}
	or := func(value, usual string) string {
		if value == "" {
			return usual
		}
		return value
	}
	own = append(own, cfg.Pages, cfg.Components, or(cfg.PublicDir, "public"), or(cfg.Migrations, "database/migrations"), cfg.Database,
		"app", "storage", "lyn.json", ".git", "go.mod", "main.go")
	for _, name := range own {
		if name == "" {
			continue
		}
		thing := filepath.FromSlash(name)
		if !filepath.IsAbs(thing) {
			thing = filepath.Join(root, thing)
		}
		if holds(folder, thing) {
			if rel, err := filepath.Rel(root, thing); err == nil && !strings.HasPrefix(rel, "..") {
				thing = filepath.ToSlash(rel)
			}
			return "the app's " + oneLine(thing)
		}
	}
	return ""
}

// holds reports whether thing is folder or lies in it, as written or with links resolved. The file system compares, so
// upper and lower case count where they do there. A thing that doesn't exist counts by the folders above it that do.
func holds(folder, thing string) bool {
	f, err := os.Stat(folder)
	if err != nil {
		return false
	}
	for p := thing; ; p = filepath.Dir(p) {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			for r := real; ; r = filepath.Dir(r) {
				if fi, err := os.Stat(r); err == nil && os.SameFile(f, fi) {
					return true
				}
				if r == filepath.Dir(r) {
					break
				}
			}
		}
		if p == filepath.Dir(p) {
			return false
		}
	}
}

// folder empties a cache folder (its real path) of what is Lyn's, and reports whether there was any.
func (c *clearing) folder(dir string) bool {
	if filepath.Base(dir) == Name {
		for _, e := range c.list(dir) {
			c.tree(filepath.Join(dir, e.Name()))
		}
		return true
	}
	found := c.files(dir, func(p string) bool {
		return online.MatchString(filepath.Base(p)) || filepath.Base(p) == "overlay.json" && isOverlay(p)
	})
	named := func(names *regexp.Regexp) func(string) bool {
		return func(p string) bool { return names.MatchString(filepath.Base(p)) }
	}
	if c.generated(filepath.Join(dir, "gen")) {
		found = true
	}
	studio := filepath.Join(dir, "studio")
	if isDir(studio) {
		for _, in := range []struct {
			dir   string
			names *regexp.Regexp
		}{{filepath.Join(studio, "mail"), mail}, {filepath.Join(studio, "runs"), runs}, {studio, kept}} {
			found = c.inFolder(in.dir, named(in.names)) || found
		}
	}
	return c.inFolder(filepath.Join(dir, "studio-demos"), named(demos)) || found
}

// isDir reports whether p is a folder, and no link to one.
func isDir(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.IsDir()
}

// isOverlay reports whether the file is a build overlay, or the beginning of one (a build was stopped).
func isOverlay(p string) bool {
	const begins = "{\n  \"Replace\": "
	b, err := os.ReadFile(p)
	return err == nil && (strings.HasPrefix(string(b), begins) || strings.HasPrefix(begins, string(b)))
}

// Theirs reports whether file, the overlay that a build is about to write, is somebody else's: an app with "cache": "."
// can have an overlay.json of its own.
func Theirs(file string) bool {
	real, _ := filepath.EvalSymlinks(filepath.Dir(file))
	return filepath.Base(real) != Name && exists(file) && !isOverlay(file)
}

func (c *clearing) list(dir string) []fs.DirEntry {
	entries, err := os.ReadDir(dir)
	if err != nil {
		c.stuck = append(c.stuck, dir)
	}
	return entries
}

// generated deletes the Go files that Lyn generated in dir and the folders in it, and these folders when they are empty then.
func (c *clearing) generated(dir string) (found bool) {
	if !isDir(dir) {
		return false
	}
	for _, e := range c.list(dir) {
		if p := filepath.Join(dir, e.Name()); e.IsDir() {
			found = c.generated(p) || found
		} else if e.Type().IsRegular() && source.IsGeneratedFile(p) {
			found = c.remove(p) || found
		}
	}
	if found {
		c.removeIfEmpty(dir)
	}
	return found
}

// files deletes the files of dir that are Lyn's.
func (c *clearing) files(dir string, lyns func(string) bool) (found bool) {
	for _, e := range c.list(dir) {
		if p := filepath.Join(dir, e.Name()); !e.IsDir() && lyns(p) {
			found = c.remove(p) || found
		}
	}
	return found
}

// inFolder is files, and then dir itself goes when it is empty. A link stays: Lyn makes none.
func (c *clearing) inFolder(dir string, lyns func(string) bool) bool {
	if !isDir(dir) {
		return false
	}
	found := c.files(dir, lyns)
	c.removeIfEmpty(dir)
	return found
}

// tree deletes a file, a link, or a folder with all that is in it.
func (c *clearing) tree(p string) {
	if isDir(p) {
		entries, err := os.ReadDir(p)
		if err != nil {
			c.stuck = append(c.stuck, p)
			return
		}
		n := len(c.stuck)
		for _, e := range entries {
			c.tree(filepath.Join(p, e.Name()))
		}
		if len(c.stuck) > n {
			return // what is in it was named already
		}
	}
	c.remove(p)
}

func (c *clearing) removeIfEmpty(dir string) {
	if entries, err := os.ReadDir(dir); err == nil && len(entries) == 0 {
		c.remove(dir)
	}
}

func (c *clearing) remove(p string) bool {
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		c.stuck = append(c.stuck, p)
		return false
	}
	return true
}
