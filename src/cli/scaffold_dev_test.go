package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The ./dev script of a new app runs lyn from the app's own dependency, with no lyn on the PATH.
func TestDevScript(t *testing.T) {
	src := repoRoot(t)
	oldVersion, oldDir := lynBuildVersion, lynSourceDir
	lynBuildVersion, lynSourceDir = func() string { return "" }, func() string { return src }
	t.Cleanup(func() { lynBuildVersion, lynSourceDir = oldVersion, oldDir })

	dir := filepath.Join(t.TempDir(), "my app") // a space in the path must not matter
	var out, errBuf bytes.Buffer
	if code := Run([]string{"new", dir, "--minimal"}, &out, &errBuf); code != 0 {
		t.Fatalf("lyn new: exit %d: %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "./dev") {
		t.Fatalf("lyn new should tell how to start the app:\n%s", out.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "dev.cmd")); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	script := filepath.Join(dir, "dev")
	if st, err := os.Stat(script); err != nil || st.Mode()&0o100 == 0 {
		t.Fatalf("dev should be executable: %v %v", st, err)
	}

	cmd := exec.Command(script, "check")
	cmd.Dir = t.TempDir() // it works from any folder
	if b, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(b), "0 problems") {
		t.Fatalf("./dev check: %v\n%s", err, b)
	}

	cmd = exec.Command("/bin/sh", script)
	cmd.Env = []string{"PATH=" + t.TempDir() + ":/usr/bin:/bin"}
	if _, err := exec.LookPath("/usr/bin/go"); err != nil {
		if b, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(b), "Go is not installed") {
			t.Fatalf("./dev without Go: %v\n%s", err, b)
		}
	}
}
