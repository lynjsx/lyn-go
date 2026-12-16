package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/lyn"
)

func TestLynGoRequirement(t *testing.T) {
	oldVer, oldDir := lynBuildVersion, lynSourceDir
	defer func() { lynBuildVersion, lynSourceDir = oldVer, oldDir }()
	set := func(v, dir string) {
		lynBuildVersion = func() string { return v }
		lynSourceDir = func() string { return dir }
	}

	cases := []struct {
		name, version, dir, want string
		ok                       bool
	}{
		{"installed release wins over a checkout", "v0.9.0", "/src/lyn-go", "require github.com/lynjsx/lyn-go v0.9.0\n", true},
		{"source build uses its checkout", "v0.0.0-20261216035142-ea113d673f70+dirty", "/src/lyn-go",
			"require github.com/lynjsx/lyn-go v0.0.0\n\nreplace github.com/lynjsx/lyn-go => /src/lyn-go\n", true},
		{"clean pseudo-version without checkout", "v0.0.0-20261216035142-ea113d673f70", "", "require github.com/lynjsx/lyn-go v0.0.0-20261216035142-ea113d673f70\n", true},
		{"dirty build without checkout", "v0.0.0-20261216035142-ea113d673f70+dirty", "", "", false},
		{"unknown", "(devel)", "", "", false},
	}
	for _, c := range cases {
		set(c.version, c.dir)
		if got, ok := lynGoRequirement(); got != c.want || ok != c.ok {
			t.Errorf("%s: got %q, %v", c.name, got, ok)
		}
	}

	// lyn new tells the user how to add lyn-go when the binary can't tell.
	set("(devel)", "")
	dir := filepath.Join(t.TempDir(), "app")
	var out, errb bytes.Buffer
	if code := Run([]string{"new", dir, "--minimal"}, &out, &errb); code != 0 {
		t.Fatalf("lyn new: %d %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "go get github.com/lynjsx/lyn-go@latest") {
		t.Errorf("missing go get hint:\n%s", out.String())
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "go.mod")); strings.Contains(string(b), "lyn-go") {
		t.Errorf("go.mod should not name a lyn-go version it can't know:\n%s", b)
	}
}

func TestLynSourceDetection(t *testing.T) {
	// The test binary is compiled from this checkout.
	if dir := lynSourceDir(); dir != repoRoot(t) {
		t.Errorf("lynSourceDir = %q, want %q", dir, repoRoot(t))
	}
	_ = lynBuildVersion()
	if v := moduleVersion(&debug.BuildInfo{Main: debug.Module{Path: lynGoModule, Version: "v1.2.3"}}, true); v != "v1.2.3" {
		t.Errorf("moduleVersion = %q", v)
	}
	if moduleVersion(&debug.BuildInfo{Main: debug.Module{Path: "example.com/app", Version: "v1.0.0"}}, true) != "" || moduleVersion(nil, false) != "" {
		t.Error("moduleVersion of another module or without build info")
	}
	if checkoutOf("github.com/lynjsx/lyn-go/src/cli/x.go", true) != "" || checkoutOf("", false) != "" {
		t.Error("checkoutOf a -trimpath path")
	}
	other := t.TempDir()
	writeFile(t, filepath.Join(other, "go.mod"), "module example.com/other\n")
	if lynCheckout(other) != "" || lynCheckout(t.TempDir()) != "" {
		t.Error("lynCheckout accepted a directory without the lyn-go module")
	}
}

func TestVersionCommand(t *testing.T) {
	if v := moduleVersion(&debug.BuildInfo{Main: debug.Module{Path: lynGoModule, Version: "(devel)"}}, true); v != "" {
		t.Fatalf("moduleVersion((devel)) = %q, want \"\"", v)
	}
	for _, arg := range []string{"version", "--version", "-v"} {
		var out, errb bytes.Buffer
		if code := Run([]string{arg}, &out, &errb); code != 0 {
			t.Fatalf("lyn %s exit %d: %s", arg, code, errb.String())
		}
		if !strings.HasPrefix(out.String(), "lyn-go v"+lyn.Version+" ") {
			t.Fatalf("lyn %s printed %q", arg, out.String())
		}
	}

	origVersion, origSource := lynBuildVersion, lynSourceDir
	t.Cleanup(func() { lynBuildVersion, lynSourceDir = origVersion, origSource })
	lynSourceDir = func() string { return "" }

	cases := map[string]string{
		"v" + lyn.Version:                    "lyn-go v" + lyn.Version + " go",
		"v0.0.0-20261216044500-0123456789ab": "lyn-go v" + lyn.Version + " (v0.0.0-20261216044500-0123456789ab) go",
		"":                                   "lyn-go v" + lyn.Version + " go",
	}
	for build, want := range cases {
		lynBuildVersion = func() string { return build }
		if got := versionLine(); !strings.HasPrefix(got, want) {
			t.Fatalf("build %q: versionLine() = %q, want prefix %q", build, got, want)
		}
	}
	lynBuildVersion = func() string { return "" }
	lynSourceDir = func() string { return "/src/lyn-go" }
	if got := versionLine(); !strings.HasPrefix(got, "lyn-go v"+lyn.Version+" (source: /src/lyn-go) go") {
		t.Fatalf("source build: versionLine() = %q", got)
	}
}
