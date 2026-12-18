package runtime

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"sync"
)

//go:embed dist/*
var distFS embed.FS

//go:embed testdata/fake-dom.js testdata/fake-browser.js
var testBrowser embed.FS

// TestBrowser returns the source of fake-dom.js or fake-browser.js: the DOM for Node that the tests of the
// runtime use, and src/lyntest to run a page's browser code. They are in no app's binary, only in test binaries.
func TestBrowser(name string) (string, error) {
	b, err := testBrowser.ReadFile("testdata/" + name)
	return string(b), err
}

// Runtime part names for optional browser modules.
const (
	PartCall = "call"
	PartLive = "live"
)

// GoStdlib holds the pre-minified tree-shakable Go browser stdlib map.
type GoStdlib struct {
	Params    string              `json:"params"`
	Helpers   map[string]string   `json:"helpers"`
	Functions map[string]string   `json:"functions"`
	Needs     map[string][]string `json:"needs"`
}

var (
	once       sync.Once
	cachedDist map[string]string
	cachedHash map[string]string
	goStdlib   GoStdlib
)

func loadAssets(fsys fs.ReadFileFS) (map[string]string, map[string]string, GoStdlib) {
	dist := make(map[string]string)
	hash := make(map[string]string)
	names := []string{"lyn", "nav", "hmr", "blocks", "components", "context", PartLive, PartCall, "server"}
	for _, n := range names {
		b, err := fsys.ReadFile("dist/" + n + ".js")
		if err != nil {
			panic("lyn runtime missing dist/" + n + ".js: " + err.Error())
		}
		s := string(b)
		dist[n] = s
		sum := sha256.Sum256(b)
		hash[n] = hex.EncodeToString(sum[:6])
	}
	gb, err := fsys.ReadFile("dist/go.json")
	if err != nil {
		panic("lyn runtime missing dist/go.json: " + err.Error())
	}
	var stdlib GoStdlib
	if err := json.Unmarshal(gb, &stdlib); err != nil {
		panic("lyn runtime invalid dist/go.json: " + err.Error())
	}
	return dist, hash, stdlib
}

func initAssets() {
	once.Do(func() {
		cachedDist, cachedHash, goStdlib = loadAssets(distFS)
	})
}

// Part returns the minified JS for a runtime part ("lyn", "nav", "hmr", "blocks", "components", "context", "live", "call", "server").
func Part(name string) (string, bool) {
	initAssets()
	s, ok := cachedDist[name]
	return s, ok
}

// Hash returns the 12-char content hash for a served runtime part ("lyn", "nav", "hmr").
func Hash(name string) string {
	initAssets()
	return cachedHash[name]
}

// GoStdlibNames returns the set of Go stdlib helper names compiled into go.json.
func GoStdlibNames() map[string]bool {
	initAssets()
	out := make(map[string]bool, len(goStdlib.Functions))
	for k := range goStdlib.Functions {
		out[k] = true
	}
	return out
}

var (
	reUsesBlocks     = regexp.MustCompile(`__pe\.(?:h|frag|l|t|c)\(|\bblocks:\s*\{`)
	reUsesComponents = regexp.MustCompile(`__pe\.c\(`)
	reUsesContext    = regexp.MustCompile(`\bcontext:\s*\{`)
	reUsesLive       = regexp.MustCompile(`\blive:\s*true\b|data-pe-live|__lyn\.live\b|__lyn\.extend\(['"]live['"]`)
	reUsesCall       = regexp.MustCompile(`\bcalls:\s*\[|__call\(|__lyn\.extend\(['"]call['"]`)
	reUsesServer     = regexp.MustCompile(`__lyn\.(?:callServer|serverValue)\(`)
	reGoFnCall       = regexp.MustCompile(`__pe\.(?:go|php)\.([A-Za-z_]\w*)`)
)

// InlinePrelude returns the inline runtime modules and tree-shaken Go stdlib helpers
// referenced by componentJS. Returns "" if nothing extra is needed.
func InlinePrelude(componentJS string) string {
	initAssets()
	var buf strings.Builder

	if reUsesBlocks.MatchString(componentJS) {
		buf.WriteString(cachedDist["blocks"])
		buf.WriteByte('\n')
	}
	if reUsesComponents.MatchString(componentJS) {
		buf.WriteString(cachedDist["components"])
		buf.WriteByte('\n')
	}
	if reUsesContext.MatchString(componentJS) {
		buf.WriteString(cachedDist["context"])
		buf.WriteByte('\n')
	}
	if reUsesLive.MatchString(componentJS) {
		buf.WriteString(cachedDist[PartLive])
		buf.WriteByte('\n')
	}
	if reUsesCall.MatchString(componentJS) {
		buf.WriteString(cachedDist[PartCall])
		buf.WriteByte('\n')
	}
	if reUsesServer.MatchString(componentJS) {
		buf.WriteString(cachedDist["server"])
		buf.WriteByte('\n')
	}

	if goBundle := GoFunctionsFor(componentJS); goBundle != "" {
		buf.WriteString(goBundle)
		buf.WriteByte('\n')
	}

	return buf.String()
}

// GoFunctionsFor computes the transitive dependency closure of __pe.go.* helpers referenced in componentJS
// and emits a compact __pe.go.extend(...) snippet.
func GoFunctionsFor(componentJS string) string {
	initAssets()
	matches := reGoFnCall.FindAllStringSubmatch(componentJS, -1)
	if len(matches) == 0 {
		return ""
	}
	needed := make(map[string]bool)
	var queue []string
	for _, m := range matches {
		name := m[1]
		if _, ok := goStdlib.Functions[name]; ok && !needed[name] {
			needed[name] = true
			queue = append(queue, name)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, dep := range goStdlib.Needs[cur] {
			if !needed[dep] {
				needed[dep] = true
				queue = append(queue, dep)
			}
		}
	}
	var helperNames, fnNames []string
	for name := range needed {
		if _, ok := goStdlib.Helpers[name]; ok {
			helperNames = append(helperNames, name)
		} else if _, ok := goStdlib.Functions[name]; ok {
			fnNames = append(fnNames, name)
		}
	}
	if len(fnNames) == 0 {
		return ""
	}
	sort.Strings(helperNames)
	sort.Strings(fnNames)

	var b strings.Builder
	b.WriteString(fmt.Sprintf("__pe.go.extend((%s)=>{", goStdlib.Params))
	for _, h := range helperNames {
		b.WriteString(goStdlib.Helpers[h])
		b.WriteByte(';')
	}
	b.WriteString("return{")
	for i, f := range fnNames {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(goStdlib.Functions[f])
	}
	b.WriteString("}});")
	return b.String()
}
