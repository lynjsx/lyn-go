package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"html"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/lynjsx/lyn-go/src/compiler"
)

// Coverage for Lyn projects.
//
// The generated `_lyn.go` files only exist through the build overlay, and `go test -cover` hands the
// cover tool their overlay paths, which it then fails to open (the go command does not apply the
// overlay to cover's inputs). `lyn test` therefore runs `go test` with `-toolexec="lyn toolexec"`,
// which swaps overlay paths for the generated files on disk before running the cover tool. Thanks to
// the //line directives the profile then reports `.lyng` files and lines, and `lyn cover` turns it
// into a per-function or HTML report (`go tool cover` can neither find the overlay files nor parse JSX).

// lynExecutable returns the path of the running lyn binary (replaced in tests).
var lynExecutable = os.Executable

// goCommand returns the go binary (replaced in tests).
var goCommand = func() string { return "go" }

// runGoTest implements `lyn test [go test flags] [packages]`: compile the project in the current
// directory, then run `go test` with its overlay (and the cover shim when coverage is requested).
func runGoTest(args []string, stdout, stderr io.Writer) int {
	res, err := safeCompileProject(".", true)
	if res != nil && len(res.Errors) > 0 {
		return PrintCheck(stderr, res, "text")
	}
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	goArgs := []string{"test"}
	env := os.Environ()
	if res.OverlayPath != "" {
		goArgs = append(goArgs, "-overlay="+res.OverlayPath)
		env = append(env, "LYN_OVERLAY="+res.OverlayPath)
	}
	if wantsCoverage(args) && !hasGoFlag(args, "toolexec") {
		self, err := lynExecutable()
		if err != nil {
			fmt.Fprintf(stderr, "Error: %v\n", err)
			return 1
		}
		goArgs = append(goArgs, "-toolexec="+strconv.Quote(self)+" toolexec")
	}
	goArgs = append(goArgs, args...)
	return runCommand(exec.Command(goCommand(), goArgs...), env, os.Stdin, stdout, stderr)
}

func runCommand(cmd *exec.Cmd, env []string, stdin io.Reader, stdout, stderr io.Writer) int {
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode()
		}
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	return 0
}

// hasGoFlag reports whether args set the go flag name (`-name`, `--name`, `-name=...`).
func hasGoFlag(args []string, name string) bool {
	for _, a := range args {
		a = strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-")
		if a == name || strings.HasPrefix(a, name+"=") {
			return true
		}
	}
	return false
}

func wantsCoverage(args []string) bool {
	for _, f := range []string{"cover", "coverprofile", "coverpkg", "covermode"} {
		if hasGoFlag(args, f) {
			return true
		}
	}
	return false
}

// runToolexec implements `lyn toolexec <tool> [args]`, the -toolexec shim: it runs the tool, and for
// the cover tool first replaces overlay paths of generated files with the files on disk.
func runToolexec(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, `Usage: go test -toolexec="lyn toolexec" -overlay=.lyn-cache/overlay.json ...`)
		return 1
	}
	tool, toolArgs := args[0], args[1:]
	if strings.TrimSuffix(filepath.Base(tool), ".exe") == "cover" {
		toolArgs = overlayActualPaths(toolArgs, os.Getenv("LYN_OVERLAY"))
	}
	return runCommand(exec.Command(tool, toolArgs...), os.Environ(), os.Stdin, stdout, stderr)
}

// overlayActualPaths replaces every argument that names a file of a Lyn build overlay with the file the
// overlay maps it to. The overlay is overlayFile, or else found from the file's directory upwards.
func overlayActualPaths(args []string, overlayFile string) []string {
	cache := map[string]map[string]string{}
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = a
		if !strings.HasSuffix(a, ".go") || !filepath.IsAbs(a) {
			continue
		}
		if _, err := os.Stat(a); err == nil {
			continue
		}
		files := []string{overlayFile}
		if overlayFile == "" {
			files = overlayCandidates(filepath.Dir(a))
		}
		for _, f := range files {
			repl, ok := cache[f]
			if !ok {
				repl = readOverlay(f)
				cache[f] = repl
			}
			if actual, ok := repl[a]; ok {
				out[i] = actual
				break
			}
		}
	}
	return out
}

// overlayCandidates lists the overlay files of the Lyn projects containing dir, innermost first.
func overlayCandidates(dir string) []string {
	var out []string
	for {
		cacheDir := ".lyn-cache"
		if b, err := os.ReadFile(filepath.Join(dir, "lyn.json")); err == nil {
			var cfg struct {
				Cache string `json:"cache"`
			}
			if json.Unmarshal(b, &cfg) == nil && cfg.Cache != "" {
				cacheDir = cfg.Cache
			}
		}
		if !filepath.IsAbs(cacheDir) {
			cacheDir = filepath.Join(dir, cacheDir)
		}
		out = append(out, filepath.Join(cacheDir, "overlay.json"))
		parent := filepath.Dir(dir)
		if parent == dir {
			return out
		}
		dir = parent
	}
}

func readOverlay(file string) map[string]string {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var ov struct {
		Replace map[string]string `json:"Replace"`
	}
	_ = json.Unmarshal(b, &ov)
	return ov.Replace
}

// coverBlock is one block of a coverage profile.
type coverBlock struct {
	startLine, startCol, endLine, endCol, stmts int
	count                                       int64
}

type coverFile struct {
	name   string // as in the profile: import path + "/" + file name
	path   string // on disk (the generated file for overlay files); "" if not found
	blocks []coverBlock
}

// parseProfile reads a coverage profile, merging blocks that several test binaries reported.
func parseProfile(r io.Reader) (string, []*coverFile, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	mode := ""
	byName := map[string]*coverFile{}
	index := map[string]int{} // file + block -> position in blocks
	var files []*coverFile
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if n == 1 && strings.HasPrefix(line, "mode: ") {
			mode = strings.TrimPrefix(line, "mode: ")
			continue
		}
		var b coverBlock
		colon := strings.LastIndex(line, ":")
		if colon < 0 {
			return "", nil, fmt.Errorf("line %d: bad profile line %q", n, line)
		}
		name := line[:colon]
		if _, err := fmt.Sscanf(line[colon+1:], "%d.%d,%d.%d %d %d", &b.startLine, &b.startCol, &b.endLine, &b.endCol, &b.stmts, &b.count); err != nil {
			return "", nil, fmt.Errorf("line %d: bad profile line %q", n, line)
		}
		f := byName[name]
		if f == nil {
			f = &coverFile{name: name}
			byName[name] = f
			files = append(files, f)
		}
		key := name + line[colon:strings.LastIndex(line, " ")]
		if i, ok := index[key]; ok {
			if mode == "set" {
				f.blocks[i].count = max(f.blocks[i].count, b.count)
			} else {
				f.blocks[i].count += b.count
			}
			continue
		}
		index[key] = len(f.blocks)
		f.blocks = append(f.blocks, b)
	}
	if err := sc.Err(); err != nil {
		return "", nil, err
	}
	if mode == "" {
		return "", nil, errors.New("not a coverage profile (no mode line)")
	}
	sort.Slice(files, func(i, j int) bool { return files[i].name < files[j].name })
	return mode, files, nil
}

// packageDirs maps import paths to directories with `go list`, using the project's overlay so packages
// made only of `.lyng` files are found.
var packageDirs = func(importPaths []string, overlay string) (map[string]string, error) {
	args := []string{"list", "-e", "-f", "{{.ImportPath}}\t{{.Dir}}"}
	if overlay != "" {
		args = append(args, "-overlay="+overlay)
	}
	out, err := exec.Command(goCommand(), append(args, importPaths...)...).Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %v", err)
	}
	dirs := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if ip, dir, ok := strings.Cut(l, "\t"); ok && dir != "" {
			dirs[ip] = dir
		}
	}
	return dirs, nil
}

// locateFiles sets the path of each profile file: the file in its package directory, or the generated
// file the project's overlay maps it to.
func locateFiles(files []*coverFile, overlay string) error {
	seen := map[string]bool{}
	var ips []string
	for _, f := range files {
		if ip := path.Dir(f.name); !seen[ip] {
			seen[ip] = true
			ips = append(ips, ip)
		}
	}
	dirs, err := packageDirs(ips, overlay)
	if err != nil {
		return err
	}
	repl := readOverlay(overlay)
	for _, f := range files {
		dir, ok := dirs[path.Dir(f.name)]
		if !ok {
			continue
		}
		p := filepath.Join(dir, path.Base(f.name))
		if actual, ok := repl[p]; ok {
			p = actual
		}
		if _, err := os.Stat(p); err == nil {
			f.path = p
		}
		if strings.HasSuffix(f.name, ".lyng") {
			gen := filepath.Join(dir, strings.TrimSuffix(path.Base(f.name), ".lyng")+"_lyn.go")
			if actual, ok := repl[gen]; ok {
				gen = actual
			}
			remapLyngBlocks(f, gen)
		}
	}
	return nil
}

// remapLyngBlocks converts the lines of a `.lyng` profile entry to `.lyng` lines. The cover tool names
// a function's file after its //line directive but records the lines of the generated file it read
// (it ignores //line for lines), so the blocks carry generated-file lines; the generated file's own
// directives translate them. Blocks in purely generated code keep counting in the totals but get line 0.
//
// Before Go 1.27 the cover tool applied //line directives to lines as well, so the blocks already carry
// `.lyng` lines. Those come with column 0 (a //line directive gives no column), while a position in the
// generated file always has a column of 1 or more: such profiles are left as they are.
func remapLyngBlocks(f *coverFile, genPath string) {
	if blocksHaveLyngLines(f.blocks) {
		return
	}
	src, err := os.ReadFile(genPath)
	if err != nil {
		return
	}
	lyngBase := path.Base(f.name)
	lines := strings.Split(string(src), "\n")
	toLyng := make([]int, len(lines)+2) // generated line -> .lyng line (0: generated code)
	cur, next := false, 0
	for i, l := range lines {
		if rest, ok := strings.CutPrefix(l, "//line "); ok {
			colon := strings.LastIndexByte(rest, ':')
			n, _ := strconv.Atoi(rest[colon+1:])
			cur, next = path.Base(filepath.ToSlash(rest[:colon])) == lyngBase, n
			continue
		}
		if cur {
			toLyng[i+1] = next
		}
		next++
	}
	at := func(l int) int {
		if l > 0 && l < len(toLyng) {
			return toLyng[l]
		}
		return 0
	}
	for i := range f.blocks {
		b := &f.blocks[i]
		b.startLine, b.endLine = at(b.startLine), at(b.endLine)
		if b.startLine == 0 {
			b.endLine = 0
		} else if b.endLine < b.startLine {
			b.endLine = b.startLine
		}
		b.startCol, b.endCol = 0, 0
	}
}

// blocksHaveLyngLines reports whether every block has columns 0: lines the cover tool took from //line
// directives (Go 1.26 and older) rather than generated-file lines.
func blocksHaveLyngLines(blocks []coverBlock) bool {
	for _, b := range blocks {
		if b.startCol != 0 || b.endCol != 0 {
			return false
		}
	}
	return len(blocks) > 0
}

// coverFuncs returns the functions of a covered file (`.lyng` lines for `.lyng` files).
func coverFuncs(f *coverFile) ([]compiler.FuncSpan, error) {
	src, err := os.ReadFile(f.path)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(f.path, ".lyng") {
		return compiler.LyngFuncs(f.path, string(src))
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, f.path, src, 0)
	if err != nil {
		return nil, err
	}
	var out []compiler.FuncSpan
	for _, d := range file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
			// Unadjusted lines: the profile names a generated file only for its own (unmapped) lines.
			out = append(out, compiler.FuncSpan{
				Name:      fd.Name.Name,
				StartLine: fset.PositionFor(fd.Pos(), false).Line,
				EndLine:   fset.PositionFor(fd.End(), false).Line,
			})
		}
	}
	return out, nil
}

func percent(covered, total int) float64 {
	if total == 0 {
		return 100
	}
	return 100 * float64(covered) / float64(total)
}

// writeFuncReport prints the coverage of each function and the total, like `go tool cover -func`.
func writeFuncReport(w io.Writer, files []*coverFile) error {
	tw := tabwriter.NewWriter(w, 0, 8, 1, '\t', 0)
	var covered, total int
	for _, f := range files {
		for _, b := range f.blocks {
			total += b.stmts
			if b.count > 0 {
				covered += b.stmts
			}
		}
		if f.path == "" {
			continue
		}
		funcs, err := coverFuncs(f)
		if err != nil {
			return fmt.Errorf("%s: %v", f.name, err)
		}
		for _, fn := range funcs {
			var c, t int
			for _, b := range f.blocks {
				if b.startLine > 0 && b.startLine >= fn.StartLine && b.endLine <= fn.EndLine {
					t += b.stmts
					if b.count > 0 {
						c += b.stmts
					}
				}
			}
			if t > 0 {
				fmt.Fprintf(tw, "%s:%d:\t%s\t%.1f%%\n", f.name, fn.StartLine, fn.Name, percent(c, t))
			}
		}
	}
	fmt.Fprintf(tw, "total:\t(statements)\t%.1f%%\n", percent(covered, total))
	return tw.Flush()
}

// writeHTMLReport writes one page with every file of the profile, coloured by line: covered, not
// covered, or partly covered (`.lyng` lines map to whole generated statements, so lines are the unit).
func writeHTMLReport(w io.Writer, files []*coverFile) error {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>Lyn coverage</title><style>
body{background:#111;color:#ddd;font:13px ui-monospace,Menlo,monospace;margin:0}
header{position:sticky;top:0;background:#222;padding:8px;border-bottom:1px solid #333}
select{font:inherit} .file{display:none} .file:target,.file.on{display:block}
pre{margin:0;padding:8px} .ln{color:#666;user-select:none;display:inline-block;width:5ch;text-align:right;margin-right:1ch}
.cov{color:#2ecc71} .miss{color:#ff5f56} .part{color:#f5c542}
</style></head><body><header><select onchange="show(this.value)">`)
	for i, f := range files {
		fmt.Fprintf(&b, `<option value="f%d">%s (%.1f%%)</option>`, i, html.EscapeString(f.name), fileCoverage(f))
	}
	b.WriteString(`</select> <span class="cov">covered</span> <span class="part">partly covered</span> <span class="miss">not covered</span></header>`)
	for i, f := range files {
		fmt.Fprintf(&b, `<div class="file" id="f%d"><pre>`, i)
		if f.path == "" {
			b.WriteString("(source not found)")
		} else {
			src, err := os.ReadFile(f.path)
			if err != nil {
				return err
			}
			status := lineStatus(f)
			for n, line := range strings.Split(strings.TrimSuffix(string(src), "\n"), "\n") {
				cls := status[n+1]
				fmt.Fprintf(&b, `<span class="ln">%d</span>`, n+1)
				if cls != "" {
					fmt.Fprintf(&b, `<span class="%s">%s</span>`+"\n", cls, html.EscapeString(line))
				} else {
					b.WriteString(html.EscapeString(line) + "\n")
				}
			}
		}
		b.WriteString("</pre></div>")
	}
	b.WriteString(`<script>function show(id){document.querySelectorAll('.file').forEach(e=>e.classList.toggle('on',e.id===id))}show('f0')</script></body></html>`)
	_, err := io.WriteString(w, b.String())
	return err
}

func fileCoverage(f *coverFile) float64 {
	var c, t int
	for _, b := range f.blocks {
		t += b.stmts
		if b.count > 0 {
			c += b.stmts
		}
	}
	return percent(c, t)
}

// lineStatus classifies each line that holds statements: "cov", "miss" or "part".
func lineStatus(f *coverFile) map[int]string {
	hit, miss := map[int]bool{}, map[int]bool{}
	for _, b := range f.blocks {
		if b.stmts == 0 || b.startLine == 0 {
			continue
		}
		for l := b.startLine; l <= b.endLine; l++ {
			if b.count > 0 {
				hit[l] = true
			} else {
				miss[l] = true
			}
		}
	}
	out := map[int]string{}
	for l := range hit {
		out[l] = "cov"
	}
	for l := range miss {
		if hit[l] {
			out[l] = "part"
		} else {
			out[l] = "miss"
		}
	}
	return out
}

// runCover implements `lyn cover -func=<profile>` and `lyn cover -html=<profile> [-o file]`.
func runCover(args []string, stdout, stderr io.Writer) int {
	var funcProfile, htmlProfile, outFile string
	for i := 0; i < len(args); i++ {
		if v, next, ok := parseFlagValue(args, i, "-func"); ok {
			funcProfile, i = v, next
		} else if v, next, ok := parseFlagValue(args, i, "-html"); ok {
			htmlProfile, i = v, next
		} else if v, next, ok := parseFlagValue(args, i, "-o"); ok {
			outFile, i = v, next
		}
	}
	profile := funcProfile + htmlProfile
	if (funcProfile == "") == (htmlProfile == "") {
		fmt.Fprintln(stderr, "Usage: lyn cover -func=<profile> | -html=<profile> [-o file.html]")
		return 1
	}
	pf, err := os.Open(profile)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	_, files, err := parseProfile(pf)
	pf.Close()
	if err != nil {
		fmt.Fprintf(stderr, "Error: %s: %v\n", profile, err)
		return 1
	}
	overlay := os.Getenv("LYN_OVERLAY")
	if overlay == "" {
		wd, _ := os.Getwd()
		overlay = overlayCandidates(wd)[0]
	}
	if _, err := os.Stat(overlay); err != nil {
		overlay = "" // not compiled yet: plain Go packages only
	}
	if err := locateFiles(files, overlay); err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	if funcProfile != "" {
		err = writeFuncReport(stdout, files)
	} else {
		w := stdout
		if outFile != "" {
			f, ferr := os.Create(outFile)
			if ferr != nil {
				fmt.Fprintf(stderr, "Error: %v\n", ferr)
				return 1
			}
			defer f.Close()
			w = f
		}
		err = writeHTMLReport(w, files)
	}
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}
	return 0
}
