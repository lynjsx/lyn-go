package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/lynjsx/lyn-go/lyn"
)

const lynGoModule = "github.com/lynjsx/lyn-go"

var (
	reReleaseVersion = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)
	// A pseudo-version (vX.Y.Z-[0.]yyyymmddhhmmss-commit) names a commit the go command can download.
	rePseudoVersion = regexp.MustCompile(`^v\d+\.\d+\.\d+-(?:0\.)?\d{14}-[0-9a-f]{12}$`)
)

// lynBuildVersion returns the lyn-go version this binary was built from ("" when unknown).
var lynBuildVersion = func() string { return moduleVersion(debug.ReadBuildInfo()) }

func moduleVersion(bi *debug.BuildInfo, ok bool) string {
	if ok && bi.Main.Path == lynGoModule && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return ""
}

// lynSourceDir returns the lyn-go checkout this binary was compiled from, if it is still on disk.
var lynSourceDir = func() string {
	_, file, _, ok := runtime.Caller(0)
	return checkoutOf(file, ok)
}

// checkoutOf returns the lyn-go checkout containing this source file (src/cli/<file>).
func checkoutOf(file string, ok bool) string {
	if !ok || !filepath.IsAbs(file) { // -trimpath builds record module-relative paths
		return ""
	}
	return lynCheckout(filepath.Dir(filepath.Dir(filepath.Dir(file))))
}

// lynCheckout returns dir when it holds the lyn-go module.
func lynCheckout(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil || !strings.HasPrefix(strings.TrimSpace(string(b)), "module "+lynGoModule+"\n") {
		return ""
	}
	return dir
}

// lynGoRequirement returns the go.mod lines that make a new app use the lyn-go this binary came from:
//   - installed at a release (go install .../cmd/lyn@v0.9.0): require that release;
//   - built from a source checkout (go build ./cmd/lyn): replace with that checkout, so the app builds
//     offline and with the same, possibly unreleased, code as the CLI;
//   - otherwise a downloadable pseudo-version of the commit it was built from.
//
// ok is false when none applies: the app then needs `go get github.com/lynjsx/lyn-go@latest`.
func lynGoRequirement() (lines string, ok bool) {
	v := lynBuildVersion()
	if reReleaseVersion.MatchString(v) {
		return "require " + lynGoModule + " " + v + "\n", true
	}
	if dir := lynSourceDir(); dir != "" {
		path := filepath.ToSlash(dir)
		if strings.ContainsAny(path, " \"'`,()[]{}") || strings.Contains(path, "//") {
			path = strconv.Quote(path) // go.mod's own rule
		}
		return "require " + lynGoModule + " v0.0.0\n\nreplace " + lynGoModule + " => " + path + "\n", true
	}
	if rePseudoVersion.MatchString(v) {
		return "require " + lynGoModule + " " + v + "\n", true
	}
	return "", false
}

// versionLine is what `lyn version` prints: the Lyn-Go release, plus the exact module version or
// source checkout this binary was built from when that adds information.
func versionLine() string {
	line := "lyn-go v" + lyn.Version
	switch v := lynBuildVersion(); {
	case v != "" && v != "v"+lyn.Version:
		line += " (" + v + ")"
	case v == "":
		if dir := lynSourceDir(); dir != "" {
			line += " (source: " + dir + ")"
		}
	}
	return line + " " + runtime.Version() + " " + runtime.GOOS + "/" + runtime.GOARCH
}

// goModTidy fills in go.sum for a new app (downloading lyn-go if needed), so `lyn serve` works at once.
var goModTidy = func(dir string) error {
	cmd := exec.Command("go", "mod", "tidy")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if i := strings.LastIndex(msg, "\n"); i >= 0 {
			msg = msg[i+1:]
		}
		return fmt.Errorf("%w: %s", err, msg)
	}
	return nil
}
