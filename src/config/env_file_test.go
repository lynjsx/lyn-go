package config_test

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lynjsx/lyn-go/lyn"
	"github.com/lynjsx/lyn-go/src/config"
)

// noStage takes APP_ENV and LYN_ENV out of the environment for one test (LoadEnv never overrides one that is there), and
// out of what an earlier test loaded.
func noStage(t *testing.T) {
	t.Helper()
	if err := config.LoadEnv(writeEnv(t, t.TempDir(), "LYN_ENV=\nAPP_ENV=\nSTAGE=")); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"APP_ENV", "LYN_ENV", "STAGE"} {
		t.Setenv(k, "") // puts back what was there
		_ = os.Unsetenv(k)
	}
}

// envLog collects the log.
func envLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &out
}

func TestEnvFileSaysProduction(t *testing.T) {
	envLog(t)
	dir := t.TempDir()
	for name, text := range map[string]string{
		"quotes and a comment":      "APP_ENV=\"production\" # live",
		"single quotes":             "APP_ENV='production'\t# live",
		"a tab before the comment":  "APP_ENV=production\t# live",
		"a space before it":         "APP_ENV=production # live",
		"a byte order mark":         "\ufeffAPP_ENV=production\n",
		"a letter in Latin-1":       "APP_NAME=Caf\xe9\nAPP_ENV=production\n",
		"both":                      "\xef\xbb\xbfAPP_NAME=Caf\xe9\nAPP_ENV=production",
		"lines of Windows":          "APP_NAME=x\r\nAPP_ENV=production\r\nY=1\r\n",
		"export and a tab":          "export\tAPP_ENV=production",
		"spaces around the =":       "APP_ENV = production ",
		"capitals":                  "APP_ENV=PRODUCTION",
		"another variable":          "APP_ENV=${STAGE}\nSTAGE=production",
		"a variable nobody set":     "APP_ENV=${STAGE}",
		"a misspelled one":          "APP_ENV=prodution",
		"a quote that stays open":   "APP_ENV=\"production\nX=1",
		"only one of two":           "LYN_ENV=local\nAPP_ENV=production",
		"development in the second": "LYN_ENV=production\nAPP_ENV=local",
	} {
		t.Run(name, func(t *testing.T) {
			noStage(t)
			file := filepath.Join(dir, "a.env")
			if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := config.LoadEnv(file); err != nil {
				t.Fatal(err)
			}
			if !lyn.IsProduction() {
				t.Fatalf("%q runs as in development (APP_ENV=%q)", text, os.Getenv("APP_ENV"))
			}
		})
	}
	for name, text := range map[string]string{
		"local":     "LYN_ENV=\nAPP_ENV=Local # here",
		"testing":   "APP_ENV=testing",
		"dev":       "APP_ENV=\"dev\"\t# x",
		"a comment": "LYN_ENV=\nAPP_ENV= # production",
	} {
		t.Run(name, func(t *testing.T) {
			noStage(t)
			t.Cleanup(func() { _ = config.LoadEnv(writeEnv(t, dir, "LYN_ENV=\nAPP_ENV=")) })
			if err := config.LoadEnv(writeEnv(t, dir, text)); err != nil || lyn.IsProduction() {
				t.Fatalf("%q runs as in production (%v)", text, err)
			}
		})
	}
}

func writeEnv(t *testing.T, dir, text string) string {
	t.Helper()
	file := filepath.Join(dir, "b.env")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// An empty variable in the environment (docker compose sets `APP_ENV: ${APP_ENV}` to "") doesn't hide the file's.
func TestEmptyVariableDoesNotHideTheFile(t *testing.T) {
	t.Setenv("LYN_ENV", "")
	t.Setenv("APP_ENV", "")
	dir := t.TempDir()
	t.Cleanup(func() { _ = config.LoadEnv(writeEnv(t, dir, "LYN_ENV=\nAPP_ENV=")) })
	if err := config.LoadEnv(writeEnv(t, dir, "APP_ENV=production")); err != nil || !lyn.IsProduction() {
		t.Fatalf("APP_ENV=production in .env isn't seen: %v", err)
	}
}

func TestEnvFileThatCannotBeRead(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "link.env")
	if err := os.Symlink(filepath.Join(dir, "gone.env"), link); err != nil {
		t.Skip("no links here:", err)
	}
	utf16 := filepath.Join(dir, "utf16.env")
	if err := os.WriteFile(utf16, []byte("\xff\xfeA\x00P\x00P\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(dir, "folder.env")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	closed := filepath.Join(dir, "closed.env")
	if err := os.WriteFile(closed, []byte("APP_ENV=production"), 0); err != nil {
		t.Fatal(err)
	}
	files := []string{link, utf16, folder}
	if os.Getuid() > 0 { // root reads everything
		files = append(files, closed)
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			noStage(t)
			out := envLog(t)
			config.LoadEnv(writeEnv(t, dir, "LYN_ENV=\nAPP_ENV="))
			if lyn.IsProduction() {
				t.Fatal("production before")
			}
			// the apps that `lyn new` made ignore the error
			if err := config.LoadEnv(file); err == nil {
				t.Fatal("no error")
			}
			if !config.EnvUnreadable() || !lyn.IsProduction() {
				t.Fatal("it runs as in development although the file may say production")
			}
			if !strings.Contains(out.String(), ".env file can't be read") {
				t.Fatalf("the log doesn't say why: %q", out)
			}
			// the environment says that this is development
			t.Setenv("LYN_ENV", "local")
			if lyn.IsProduction() {
				t.Fatal("LYN_ENV=local doesn't count")
			}
			_ = os.Unsetenv("LYN_ENV")
			// and once the file can be read, it counts
			if err := os.RemoveAll(file); err != nil {
				t.Fatal(err)
			}
			if err := config.LoadEnv(file); err != nil || lyn.IsProduction() {
				t.Fatalf("still production without the file: %v", err)
			}
		})
	}
}

func TestEnvFileInLatin1KeepsItsValues(t *testing.T) {
	noStage(t)
	t.Setenv("LYN_T_LATIN", "")
	_ = os.Unsetenv("LYN_T_LATIN")
	if err := config.LoadEnv(writeEnv(t, t.TempDir(), "LYN_T_LATIN=caf\xe9")); err != nil || os.Getenv("LYN_T_LATIN") != "café" {
		t.Fatalf("got %q, %v", os.Getenv("LYN_T_LATIN"), err)
	}
}

func TestUnknownEnvironmentWarnsOnce(t *testing.T) {
	noStage(t)
	out := envLog(t)
	name := fmt.Sprint("Stagging", time.Now().UnixNano()) // (the warning comes once per process, and a test may run twice)
	t.Setenv("APP_ENV", name)
	for range 3 {
		if !lyn.IsProduction() {
			t.Fatal("a name nobody knows runs as in development")
		}
	}
	if n := strings.Count(out.String(), "APP_ENV="+name+" counts as production"); n != 1 {
		t.Fatalf("%d warnings: %q", n, out)
	}
	t.Setenv("APP_ENV", "prod")
	if out.Reset(); !lyn.IsProduction() || out.Len() > 0 {
		t.Fatalf("prod: %q", out)
	}
}

func TestComments(t *testing.T) {
	got := config.ParseEnv("A= # nothing\nB=#fff\nC=a#b\nD=a\t#b\nE= x \t # y\nexported=1")
	for k, want := range map[string]string{"A": "", "B": "#fff", "C": "a#b", "D": "a", "E": "x", "exported": "1"} {
		if got[k] != want {
			t.Errorf("%s = %q, not %q", k, got[k], want)
		}
	}
}
