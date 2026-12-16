package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func writeOverlay(t *testing.T, p string, repl map[string]string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"Replace": repl})
	writeFile(t, p, string(b))
}

func TestGoFlagHelpers(t *testing.T) {
	if !hasGoFlag([]string{"-run", "X", "--toolexec=x"}, "toolexec") || hasGoFlag([]string{"-toolexecx"}, "toolexec") {
		t.Error("hasGoFlag")
	}
	for _, args := range [][]string{{"-cover"}, {"-coverprofile=c.out"}, {"-coverpkg", "./..."}, {"-covermode=atomic"}} {
		if !wantsCoverage(args) {
			t.Errorf("wantsCoverage(%v) = false", args)
		}
	}
	if wantsCoverage([]string{"-run", "Cover"}) {
		t.Error("wantsCoverage without coverage flags")
	}
}

func TestOverlayActualPaths(t *testing.T) {
	dir := t.TempDir()
	virt := filepath.Join(dir, "ui", "a_lyn.go")
	real := filepath.Join(dir, "cache", "gen", "ui", "a_lyn.go")
	existing := filepath.Join(dir, "ui", "plain.go")
	writeFile(t, existing, "package ui\n")
	writeFile(t, filepath.Join(dir, "lyn.json"), `{"cache":"cache"}`)
	writeOverlay(t, filepath.Join(dir, "cache", "overlay.json"), map[string]string{virt: real})

	args := []string{"-mode", "set", "rel.go", existing, virt, filepath.Join(dir, "ui", "unknown.go")}
	got := overlayActualPaths(args, "")
	want := []string{"-mode", "set", "rel.go", existing, real, filepath.Join(dir, "ui", "unknown.go")}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("found by lyn.json cache:\n got %v\nwant %v", got, want)
	}

	// An explicit overlay (LYN_OVERLAY) wins; a broken one maps nothing.
	other := filepath.Join(dir, "other.json")
	writeOverlay(t, other, map[string]string{virt: "/elsewhere/a_lyn.go"})
	if got := overlayActualPaths([]string{virt}, other); got[0] != "/elsewhere/a_lyn.go" {
		t.Errorf("explicit overlay: %v", got)
	}
	writeFile(t, filepath.Join(dir, "bad.json"), "{")
	if got := overlayActualPaths([]string{virt}, filepath.Join(dir, "bad.json")); got[0] != virt {
		t.Errorf("broken overlay: %v", got)
	}

	// Default cache directory, found from a nested package directory; an absolute cache setting.
	dir2 := t.TempDir()
	virt2 := filepath.Join(dir2, "ui", "pages", "b_lyn.go")
	writeOverlay(t, filepath.Join(dir2, ".lyn-cache", "overlay.json"), map[string]string{virt2: "/gen/b_lyn.go"})
	if got := overlayActualPaths([]string{virt2, virt2}, ""); got[0] != "/gen/b_lyn.go" || got[1] != "/gen/b_lyn.go" {
		t.Errorf("default cache: %v", got)
	}
	abs := filepath.Join(t.TempDir(), "abscache")
	writeFile(t, filepath.Join(dir2, "ui", "lyn.json"), `{"cache":"`+filepath.ToSlash(abs)+`"}`)
	if c := overlayCandidates(filepath.Join(dir2, "ui")); c[0] != filepath.Join(abs, "overlay.json") {
		t.Errorf("absolute cache: %v", c[0])
	}
}

// fakeTool writes an executable script that prints its arguments (and fails when asked to).
func fakeTool(t *testing.T, name string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script tools")
	}
	p := filepath.Join(t.TempDir(), name)
	writeFile(t, p, "#!/bin/sh\necho \"$@\"\ncase \" $* \" in *\" fail \"*) exit 3;; esac\nexit 0\n")
	return p
}

func TestRunToolexec(t *testing.T) {
	var out, errb bytes.Buffer
	if code := runToolexec(nil, &out, &errb); code != 1 || !strings.Contains(errb.String(), "Usage") {
		t.Fatalf("no args: %d %s", code, errb.String())
	}

	dir := t.TempDir()
	virt := filepath.Join(dir, "x_lyn.go")
	overlay := filepath.Join(dir, "overlay.json")
	writeOverlay(t, overlay, map[string]string{virt: "/gen/x_lyn.go"})
	t.Setenv("LYN_OVERLAY", overlay)

	cover := fakeTool(t, "cover")
	out.Reset()
	if code := runToolexec([]string{cover, "-mode", "set", virt}, &out, &errb); code != 0 || strings.TrimSpace(out.String()) != "-mode set /gen/x_lyn.go" {
		t.Fatalf("cover: %d %q", code, out.String())
	}
	// Other tools get their arguments unchanged, and their exit code is passed on.
	compile := fakeTool(t, "compile")
	out.Reset()
	if code := runToolexec([]string{compile, "fail", virt}, &out, &errb); code != 3 || strings.TrimSpace(out.String()) != "fail "+virt {
		t.Fatalf("compile: %d %q", code, out.String())
	}
	errb.Reset()
	if code := runToolexec([]string{filepath.Join(dir, "missing-tool")}, &out, &errb); code != 1 || errb.Len() == 0 {
		t.Fatalf("missing tool: %d %q", code, errb.String())
	}
}

func TestRunGoTestArgs(t *testing.T) {
	proj := t.TempDir()
	writeFile(t, filepath.Join(proj, "lyn.json"), `{"sources":{"ui":""}}`)
	writeFile(t, filepath.Join(proj, "go.mod"), "module app\n\ngo 1.24\n")
	writeFile(t, filepath.Join(proj, "ui", "a.lyng"), "package ui\n\nfunc A() int { return 1 }\n")
	t.Chdir(proj)

	fakeGo := fakeTool(t, "go")
	oldGo, oldExe := goCommand, lynExecutable
	defer func() { goCommand, lynExecutable = oldGo, oldExe }()
	goCommand = func() string { return fakeGo }
	lynExecutable = func() (string, error) { return "/bin/lyn", nil }

	var out, errb bytes.Buffer
	if code := runGoTest([]string{"-coverprofile=c.out", "./..."}, &out, &errb); code != 0 {
		t.Fatalf("lyn test: %d %s", code, errb.String())
	}
	got := out.String()
	if !strings.Contains(got, "test -overlay=") || !strings.Contains(got, `-toolexec="/bin/lyn" toolexec -coverprofile=c.out ./...`) {
		t.Errorf("go test args: %s", got)
	}

	// Without coverage flags, or with the user's own -toolexec, no shim.
	out.Reset()
	runGoTest([]string{"-run", "X"}, &out, &errb)
	if strings.Contains(out.String(), "toolexec") {
		t.Errorf("shim without coverage: %s", out.String())
	}
	out.Reset()
	runGoTest([]string{"-cover", "-toolexec=mine"}, &out, &errb)
	if strings.Count(out.String(), "toolexec") != 1 {
		t.Errorf("user toolexec: %s", out.String())
	}

	// The go exit code is passed on; a missing lyn executable is an error.
	out.Reset()
	if code := runGoTest([]string{"fail"}, &out, &errb); code != 3 {
		t.Errorf("exit code %d", code)
	}
	lynExecutable = func() (string, error) { return "", errors.New("no exe") }
	errb.Reset()
	if code := runGoTest([]string{"-cover"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "no exe") {
		t.Errorf("no executable: %d %s", code, errb.String())
	}

	// Compile errors stop before go test runs.
	writeFile(t, filepath.Join(proj, "ui", "a.lyng"), "package ui\n\nfunc A() lyn.Node { return (<div>) }\n")
	errb.Reset()
	if code := runGoTest(nil, &out, &errb); code != 1 || errb.Len() == 0 {
		t.Errorf("compile error: %d %s", code, errb.String())
	}
}

func TestParseProfile(t *testing.T) {
	prof := "mode: set\n" +
		"app/ui/a.lyng:3.2,4.10 2 0\n" +
		"app/ui/a.lyng:3.2,4.10 2 1\n" +
		"\n" +
		"app/b.go:1.1,2.2 1 0\n"
	mode, files, err := parseProfile(strings.NewReader(prof))
	if err != nil || mode != "set" || len(files) != 2 || files[0].name != "app/b.go" {
		t.Fatalf("parse: %v %s %+v", err, mode, files)
	}
	if b := files[1].blocks; len(b) != 1 || b[0].count != 1 || b[0].stmts != 2 || b[0].endCol != 10 {
		t.Errorf("merged set blocks: %+v", b)
	}
	_, files, _ = parseProfile(strings.NewReader("mode: count\na.go:1.1,1.5 1 2\na.go:1.1,1.5 1 3\n"))
	if files[0].blocks[0].count != 5 {
		t.Errorf("count mode sums: %+v", files[0].blocks)
	}
	for _, bad := range []string{"", "a.go:1.1,1.5 1 2\n", "mode: set\nnocolon\n", "mode: set\na.go:x 1 2\n"} {
		if _, _, err := parseProfile(strings.NewReader(bad)); err == nil {
			t.Errorf("parseProfile(%q) accepted", bad)
		}
	}
	long := "mode: set\n" + strings.Repeat("x", 17*1024*1024)
	if _, _, err := parseProfile(strings.NewReader(long)); err == nil {
		t.Error("over-long line accepted")
	}
}

const coverLyng = `package ui

import "github.com/lynjsx/lyn-go/lyn"

func Card(n int) lyn.Node {
	return (
		<div>
			<p>{n}</p>
		</div>
	)
}

func Twice(n int) int {
	if n > 0 {
		return 2 * n
	}
	return 0
}

func Never() {}
`

func TestCoverReports(t *testing.T) {
	dir := t.TempDir()
	lyng := filepath.Join(dir, "ui", "card.lyng")
	gen := filepath.Join(dir, "gen", "card_lyn.go")
	writeFile(t, lyng, coverLyng)
	writeFile(t, gen, "package ui\n\nfunc init() {\n\tx := 1\n\t_ = x\n}\n")
	files := []*coverFile{
		{name: "app/ui/card.lyng", path: lyng, blocks: []coverBlock{
			{startLine: 5, endLine: 6, stmts: 1, count: 1},
			{startLine: 13, endLine: 14, stmts: 1, count: 1},
			{startLine: 14, endLine: 15, stmts: 1, count: 0},
			{startLine: 17, endLine: 17, stmts: 1, count: 0},
			{startLine: 18, endLine: 18, stmts: 0, count: 0},
		}},
		{name: "app/ui/card_lyn.go", path: gen, blocks: []coverBlock{{startLine: 3, endLine: 5, stmts: 2, count: 1}}},
		{name: "app/ui/gone.go", blocks: []coverBlock{{startLine: 1, endLine: 1, stmts: 1, count: 0}}},
	}

	var out bytes.Buffer
	if err := writeFuncReport(&out, files); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"app/ui/card.lyng:5:", "Card", "100.0%", "app/ui/card.lyng:13:", "Twice", "33.3%", "app/ui/card_lyn.go:3:", "init", "total:", "57.1%"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("func report lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "Never") {
		t.Errorf("function without statements listed:\n%s", out.String())
	}

	out.Reset()
	if err := writeHTMLReport(&out, files); err != nil {
		t.Fatal(err)
	}
	h := out.String()
	for _, want := range []string{`<option value="f0">app/ui/card.lyng (50.0%)</option>`, `<span class="cov">func Card(n int) lyn.Node {</span>`,
		`<span class="part">	if n &gt; 0 {</span>`, `<span class="miss">	return 0</span>`, "(source not found)", "&lt;div&gt;"} {
		if !strings.Contains(h, want) {
			t.Errorf("html lacks %q", want)
		}
	}

	// Unreadable or unparsable sources are reported.
	bad := []*coverFile{{name: "app/x.go", path: filepath.Join(dir, "x.go"), blocks: files[2].blocks}}
	writeFile(t, bad[0].path, "package")
	if err := writeFuncReport(&out, bad); err == nil {
		t.Error("unparsable Go accepted")
	}
	writeFile(t, bad[0].path, "x")
	bad[0].path = filepath.Join(dir, "broken.lyng")
	writeFile(t, bad[0].path, "not go at all {")
	if err := writeFuncReport(&out, bad); err == nil {
		t.Error("unparsable .lyng accepted")
	}
	bad[0].path = filepath.Join(dir, "missing.go")
	if err := writeFuncReport(&out, bad); err == nil {
		t.Error("missing source accepted")
	}
	if err := writeHTMLReport(&out, bad); err == nil {
		t.Error("html with missing source accepted")
	}
	if percent(0, 0) != 100 {
		t.Error("percent of nothing")
	}
}

func TestRunCover(t *testing.T) {
	var out, errb bytes.Buffer
	for _, args := range [][]string{nil, {"-func=a", "-html=b"}} {
		if code := runCover(args, &out, &errb); code != 1 || !strings.Contains(errb.String(), "Usage") {
			t.Errorf("runCover(%v) = %d", args, code)
		}
	}
	dir := t.TempDir()
	t.Chdir(dir)
	errb.Reset()
	if code := runCover([]string{"-func", "missing.out"}, &out, &errb); code != 1 || errb.Len() == 0 {
		t.Errorf("missing profile: %d", code)
	}
	writeFile(t, filepath.Join(dir, "bad.out"), "garbage\n")
	if code := runCover([]string{"-func=bad.out"}, &out, &errb); code != 1 {
		t.Errorf("bad profile: %d", code)
	}

	src := filepath.Join(dir, "ui", "card.lyng")
	writeFile(t, src, coverLyng)
	// The profile names card.lyng with lines of the generated file (line 3 = card.lyng:14).
	writeFile(t, filepath.Join(dir, "c.out"), "mode: set\napp/ui/card.lyng:3.2,3.3 1 1\n")
	gen := filepath.Join(dir, ".lyn-cache", "gen", "ui", "card_lyn.go")
	writeFile(t, gen, "package ui\n//line ../../../ui/card.lyng:14\n\tif n > 0 {\n")
	writeOverlay(t, filepath.Join(dir, ".lyn-cache", "overlay.json"), map[string]string{filepath.Join(dir, "ui", "card_lyn.go"): gen})

	oldDirs := packageDirs
	defer func() { packageDirs = oldDirs }()
	var gotOverlay string
	packageDirs = func(ips []string, overlay string) (map[string]string, error) {
		gotOverlay = overlay
		return map[string]string{"app/ui": filepath.Join(dir, "ui")}, nil
	}
	out.Reset()
	if code := runCover([]string{"-func=c.out"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "Twice") {
		t.Fatalf("func: %d %s %s", code, out.String(), errb.String())
	}
	if !strings.HasSuffix(gotOverlay, filepath.Join(".lyn-cache", "overlay.json")) {
		t.Errorf("overlay not found from the working directory: %q", gotOverlay)
	}
	if code := runCover([]string{"-html=c.out", "-o", filepath.Join(dir, "c.html")}, &out, &errb); code != 0 {
		t.Fatalf("html: %d %s", code, errb.String())
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "c.html")); !strings.Contains(string(b), "Twice") {
		t.Error("html file not written")
	}
	out.Reset()
	if code := runCover([]string{"-html=c.out"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "<!DOCTYPE html>") {
		t.Errorf("html to stdout: %d", code)
	}
	if code := runCover([]string{"-html=c.out", "-o", filepath.Join(dir, "no", "such", "dir", "c.html")}, &out, &errb); code != 1 {
		t.Errorf("unwritable output: %d", code)
	}
	writeFile(t, filepath.Join(dir, "ui", "card.lyng"), "broken {")
	if code := runCover([]string{"-func=c.out"}, &out, &errb); code != 1 {
		t.Errorf("report error: %d", code)
	}

	// Without a compiled project no overlay is passed; go list failures are reported.
	t.Setenv("LYN_OVERLAY", filepath.Join(dir, "none.json"))
	packageDirs = func(ips []string, overlay string) (map[string]string, error) {
		gotOverlay = overlay
		return nil, errors.New("go list broke")
	}
	errb.Reset()
	if code := runCover([]string{"-func=c.out"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "go list broke") || gotOverlay != "" {
		t.Errorf("go list error: %d %q %q", code, errb.String(), gotOverlay)
	}
}

// TestLynTestCoverEndToEnd builds the lyn binary and measures coverage of a .lyng project with it.
func TestLynTestCoverEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("builds lyn and runs the go toolchain")
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	repo, _ := filepath.Abs("../..")
	bin := filepath.Join(t.TempDir(), "lyn")
	if out, err := exec.Command(goBin, "build", "-o", bin, filepath.Join(repo, "cmd", "lyn")).CombinedOutput(); err != nil {
		t.Fatalf("build lyn: %v\n%s", err, out)
	}
	proj := t.TempDir()
	writeFile(t, filepath.Join(proj, "go.mod"), "module app\n\ngo 1.24\n\nrequire github.com/lynjsx/lyn-go v0.0.0\n\nreplace github.com/lynjsx/lyn-go => "+filepath.ToSlash(repo)+"\n")
	writeFile(t, filepath.Join(proj, "lyn.json"), `{"sources":{"ui":""}}`)
	writeFile(t, filepath.Join(proj, "ui", "card.lyng"), coverLyng)
	writeFile(t, filepath.Join(proj, "ui", "card_test.go"), "package ui\n\nimport \"testing\"\n\nfunc TestTwice(t *testing.T) {\n\tif Twice(2) != 4 {\n\t\tt.Fatal()\n\t}\n\t_ = Card(1)\n}\n")
	run := func(args ...string) string {
		cmd := exec.Command(bin, args...)
		cmd.Dir = proj
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off", "PWD="+proj)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("lyn %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	if out := run("test", "-count=1", "-coverprofile=c.out", "./..."); !strings.Contains(out, "coverage:") {
		t.Fatalf("lyn test: %s", out)
	}
	out := run("cover", "-func=c.out")
	for _, want := range []string{"app/ui/card.lyng:5:", "Card", "app/ui/card.lyng:13:", "Twice", "66.7%", "total:"} {
		if !strings.Contains(out, want) {
			t.Errorf("lyn cover -func lacks %q:\n%s", want, out)
		}
	}
}

func TestRemapLyngBlocks(t *testing.T) {
	dir := t.TempDir()
	gen := filepath.Join(dir, "card_lyn.go")
	writeFile(t, gen, "package ui\n"+ // 1
		"//line ../../ui/card.lyng:5\n"+ // 2
		"func Card() {\n"+ // 3 -> 5
		"\tx()\n"+ // 4 -> 6
		"//line ../../ui/card.lyng:9\n"+ // 5
		"\ty()\n"+ // 6 -> 9
		"//line card_lyn.go:8\n"+ // 7
		"\tz()\n"+ // 8 -> generated
		"}\n") // 9
	f := &coverFile{name: "app/ui/card.lyng", blocks: []coverBlock{
		{startLine: 3, startCol: 2, endLine: 6, endCol: 4, stmts: 2, count: 1},
		{startLine: 6, endLine: 4, stmts: 1},
		{startLine: 8, endLine: 8, stmts: 1},
		{startLine: 99, endLine: 99, stmts: 1},
	}}
	remapLyngBlocks(f, gen)
	want := [][2]int{{5, 9}, {9, 9}, {0, 0}, {0, 0}}
	for i, b := range f.blocks {
		if b.startLine != want[i][0] || b.endLine != want[i][1] || b.startCol != 0 || b.endCol != 0 {
			t.Errorf("block %d = %d..%d (cols %d,%d), want %v", i, b.startLine, b.endLine, b.startCol, b.endCol, want[i])
		}
	}
	// Go 1.26 and older apply the //line directives themselves: blocks with column 0 already carry
	// `.lyng` lines and are left alone (remapping them again lost Twice from `lyn cover -func` on Go 1.24).
	old := &coverFile{name: "app/ui/card.lyng", blocks: []coverBlock{
		{startLine: 5, endLine: 11, stmts: 2, count: 1},
		{startLine: 13, endLine: 14, stmts: 1, count: 1},
	}}
	remapLyngBlocks(old, gen)
	if old.blocks[0].startLine != 5 || old.blocks[0].endLine != 11 || old.blocks[1].startLine != 13 || old.blocks[1].endLine != 14 {
		t.Errorf("pre-1.27 profile remapped: %+v", old.blocks)
	}
	// Without the generated file the blocks are left alone.
	g := &coverFile{name: "app/ui/x.lyng", blocks: []coverBlock{{startLine: 3, startCol: 2, endLine: 4, endCol: 1}}}
	remapLyngBlocks(g, filepath.Join(dir, "missing.go"))
	if g.blocks[0].startLine != 3 {
		t.Errorf("missing generated file changed blocks: %+v", g.blocks)
	}
	// Generated-only blocks count in the totals, not in a function or on a line.
	if st := lineStatus(f); st[0] != "" || st[9] != "part" {
		t.Errorf("line status: %v", st)
	}
}

func TestCoverCommandsDispatch(t *testing.T) {
	var out, errb bytes.Buffer
	if code := Run([]string{"cover"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "lyn cover") {
		t.Errorf("lyn cover: %d %s", code, errb.String())
	}
	errb.Reset()
	if code := Run([]string{"toolexec"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "toolexec") {
		t.Errorf("lyn toolexec: %d %s", code, errb.String())
	}
	// lyn test stops when the project cannot be written (the cache path is a file).
	proj := t.TempDir()
	writeFile(t, filepath.Join(proj, "lyn.json"), `{"sources":{"ui":""},"cache":"cachefile"}`)
	writeFile(t, filepath.Join(proj, "cachefile"), "x")
	writeFile(t, filepath.Join(proj, "ui", "a.lyng"), "package ui\n\nfunc A() int { return 1 }\n")
	t.Chdir(proj)
	errb.Reset()
	if code := Run([]string{"test"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "Error") {
		t.Errorf("lyn test with unwritable cache: %d %s", code, errb.String())
	}
}

func TestPackageDirsAndLocate(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not found")
	}
	proj := t.TempDir()
	writeFile(t, filepath.Join(proj, "go.mod"), "module app\n\ngo 1.24\n")
	writeFile(t, filepath.Join(proj, "lib", "lib.go"), "package lib\n\nfunc F() int { return 1 }\n")
	gen := filepath.Join(proj, "gen", "x_lyn.go")
	writeFile(t, gen, "package ui\n\nfunc G() int { return 2 }\n")
	overlay := filepath.Join(proj, "overlay.json")
	writeOverlay(t, overlay, map[string]string{filepath.Join(proj, "ui", "x_lyn.go"): gen})
	t.Chdir(proj)
	t.Setenv("PWD", proj)

	dirs, err := packageDirs([]string{"app/lib", "app/ui"}, overlay)
	if err != nil || dirs["app/lib"] != filepath.Join(proj, "lib") || dirs["app/ui"] != filepath.Join(proj, "ui") {
		t.Fatalf("packageDirs: %v %v", dirs, err)
	}
	if _, err := packageDirs([]string{"app/lib"}, filepath.Join(proj, "missing.json")); err == nil {
		t.Error("go list with a missing overlay succeeded")
	}

	files := []*coverFile{{name: "app/ui/x_lyn.go"}, {name: "app/lib/lib.go"}, {name: "other.example/pkg/y.go"}}
	if err := locateFiles(files, overlay); err != nil {
		t.Fatal(err)
	}
	if files[0].path != gen || files[1].path != filepath.Join(proj, "lib", "lib.go") || files[2].path != "" {
		t.Errorf("located: %q %q %q", files[0].path, files[1].path, files[2].path)
	}
}
