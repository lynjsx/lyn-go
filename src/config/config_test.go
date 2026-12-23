package config_test

import (
	"cmp"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lynjsx/lyn-go/src/config"
)

func TestParseEnvAndConfig(t *testing.T) {
	t.Setenv("LYN_OS_ONLY", "from-os")
	t.Setenv("APP_NAME", "") // (one that another test has loaded would count)
	t.Setenv("LYN_EMPTY_IN_FILE", "from-os-fallback")

	src := "# leading comment\r\n" +
		"\r\n" +
		"INVALID_LINE_NO_EQ\r\n" +
		"=LEADING_EQUALS\r\n" +
		"APP_NAME=LynGo # inline comment\r\n" +
		"export APP_ENV=\"production\"\r\n" +
		"ESCAPES=\"line1\\nline2\\r\\t\\\"ok\\\\\"\r\n" +
		"SINGLE='literal\\nvalue'\r\n" +
		"GREETING=\"Hello ${APP_NAME} (${MISSING:-fallback})\"\r\n" +
		"GREETING2=\"Again ${APP_NAME}\"\r\n" +
		"FROM_OS=\"${LYN_OS_ONLY:-nope}\"\r\n" +
		"LYN_EMPTY_IN_FILE=\r\n" +
		"FROM_OS_WHEN_EMPTY=\"${LYN_EMPTY_IN_FILE:-nope}\"\r\n" +
		"CYCLE_A=\"${CYCLE_B}\"\r\n" +
		"CYCLE_B=\"${CYCLE_A}\"\r\n" +
		"MULTILINE=\"line1\r\nline2\"\r\n" +
		"DB_PASSWORD=supersecret\r\n" +
		"UNCLOSED=\"still open\r\nlast line"

	m := config.ParseEnv(src)
	if m["APP_NAME"] != "LynGo" || m["APP_ENV"] != "production" {
		t.Fatalf("unexpected basic env parse: %+v", m)
	}
	if _, ok := m["INVALID_LINE_NO_EQ"]; ok {
		t.Fatalf("expected invalid line to be skipped")
	}
	if m["ESCAPES"] != "line1\nline2\r\t\"ok\\" {
		t.Fatalf("unexpected escapes: %q", m["ESCAPES"])
	}
	if m["SINGLE"] != `literal\nvalue` {
		t.Fatalf("unexpected single-quoted value: %q", m["SINGLE"])
	}
	if m["GREETING"] != "Hello LynGo (fallback)" {
		t.Fatalf("unexpected variable expansion: %q", m["GREETING"])
	}
	if m["GREETING2"] != "Again LynGo" {
		t.Fatalf("unexpected cached variable expansion: %q", m["GREETING2"])
	}
	if m["FROM_OS"] != "from-os" {
		t.Fatalf("expected OS expansion, got %q", m["FROM_OS"])
	}
	if m["FROM_OS_WHEN_EMPTY"] != "from-os-fallback" {
		t.Fatalf("expected OS lookup fallback for empty key, got %q", m["FROM_OS_WHEN_EMPTY"])
	}
	if m["CYCLE_A"] == "" || m["CYCLE_B"] == "" {
		t.Fatalf("expected cycle protection to return raw/non-panicking values: A=%q B=%q", m["CYCLE_A"], m["CYCLE_B"])
	}
	if m["MULTILINE"] != "line1\nline2" {
		t.Fatalf("unexpected multiline value: %q", m["MULTILINE"])
	}
	if m["UNCLOSED"] != "\"still open" {
		t.Fatalf("unexpected unclosed multiline value: %q", m["UNCLOSED"])
	}
}

func TestLoadEnvAndMaskedEnv(t *testing.T) {
	tmp := t.TempDir()
	t.Chdir(tmp)

	// Default path ".env" missing should not error.
	if err := config.LoadEnv(); err != nil {
		t.Fatalf("expected nil error for missing default .env, got %v", err)
	}

	// Non-NotExist error: reading a directory fails.
	folder := filepath.Join(tmp, "folder")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := config.LoadEnv(folder); err == nil {
		t.Fatal("expected error when loading directory path as .env file")
	}
	// (until it can be read, the process counts as production)
	if err := os.Remove(folder); err != nil {
		t.Fatal(err)
	}
	if err := config.LoadEnv(folder); err != nil {
		t.Fatal(err)
	}

	const (
		kNew      = "LYN_CFG_TEST_NEW"
		kExisting = "LYN_CFG_TEST_EXISTING"
		kEmptyOS  = "LYN_CFG_TEST_EMPTY_OS"
		kSecret   = "LYN_CFG_API_SECRET"
	)
	_ = os.Unsetenv(kNew)
	_ = os.Unsetenv(kSecret)
	t.Cleanup(func() {
		_ = os.Unsetenv(kNew)
		_ = os.Unsetenv(kSecret)
	})
	t.Setenv(kExisting, "preserve-me")
	t.Setenv(kEmptyOS, "")

	envFile := filepath.Join(tmp, ".env")
	content := kNew + "=loaded-val\n" +
		kExisting + "=should-not-overwrite\n" +
		kEmptyOS + "=from-loaded-map\n" +
		kSecret + "=top-secret-token\n"
	if err := os.WriteFile(envFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	// Default LoadEnv() picks up ".env" in current working directory.
	if err := config.LoadEnv(); err != nil {
		t.Fatalf("LoadEnv failed: %v", err)
	}
	// Missing explicit path is skipped cleanly alongside existing path.
	if err := config.LoadEnv(filepath.Join(tmp, "does-not-exist.env"), envFile); err != nil {
		t.Fatalf("LoadEnv multi-path failed: %v", err)
	}

	if got := os.Getenv(kNew); got != "loaded-val" {
		t.Fatalf("expected OS env %s=loaded-val, got %q", kNew, got)
	}
	if got := os.Getenv(kExisting); got != "preserve-me" {
		t.Fatalf("expected existing OS env preserved, got %q", got)
	}
	// Env() should fall back to loadedEnv when OS env is empty.
	if got := config.Env(kEmptyOS, "fallback"); got != "from-loaded-map" {
		t.Fatalf("expected Env fallback to loadedEnv, got %q", got)
	}
	if got := config.Env(kExisting); got != "preserve-me" {
		t.Fatalf("expected OS env value, got %q", got)
	}
	if got := config.Env("LYN_CFG_MISSING_KEY", "default-val"); got != "default-val" {
		t.Fatalf("expected default value, got %q", got)
	}
	if got := config.Env("LYN_CFG_MISSING_KEY"); got != "" {
		t.Fatalf("expected empty string when missing without default, got %q", got)
	}

	masked := config.MaskedEnv()
	if masked[kNew] != "loaded-val" {
		t.Fatalf("expected plain value in MaskedEnv for %s, got %q", kNew, masked[kNew])
	}
	if masked[kSecret] != "••••••••" {
		t.Fatalf("expected masked value for %s, got %q", kSecret, masked[kSecret])
	}
}

func TestEnvBoolAndEnvInt(t *testing.T) {
	const kb = "LYN_CFG_TEST_BOOL"
	const ki = "LYN_CFG_TEST_INT"

	// Missing -> defaults
	if !config.EnvBool("LYN_CFG_MISSING_BOOL", true) {
		t.Fatal("expected true default")
	}
	if config.EnvBool("LYN_CFG_MISSING_BOOL", false) {
		t.Fatal("expected false default")
	}

	for _, truthy := range []string{"1", "true", "TRUE", "yes", "on"} {
		t.Setenv(kb, truthy)
		if !config.EnvBool(kb, false) {
			t.Fatalf("expected %q to parse true", truthy)
		}
	}
	for _, falsy := range []string{"0", "false", "FALSE", "no", "off"} {
		t.Setenv(kb, falsy)
		if config.EnvBool(kb, true) {
			t.Fatalf("expected %q to parse false", falsy)
		}
	}
	t.Setenv(kb, "not-a-bool")
	if !config.EnvBool(kb, true) {
		t.Fatal("expected default for invalid bool")
	}

	// EnvInt
	if got := config.EnvInt("LYN_CFG_MISSING_INT", 42); got != 42 {
		t.Fatalf("expected default 42, got %d", got)
	}
	t.Setenv(ki, "128")
	if got := config.EnvInt(ki, 1); got != 128 {
		t.Fatalf("expected 128, got %d", got)
	}
	t.Setenv(ki, "abc")
	if got := config.EnvInt(ki, 99); got != 99 {
		t.Fatalf("expected fallback 99 for invalid int, got %d", got)
	}
}

func TestSetGetStringNestedPaths(t *testing.T) {
	config.Set("db.dsn", "sqlite:app.db")
	config.Set("db.pool.max", 10)
	config.Set("db.pool.idle", 2)
	// Overwrite scalar intermediate with nested map
	config.Set("scalar", "leaf")
	config.Set("scalar.nested.val", "deep")

	if got := config.String("db.dsn"); got != "sqlite:app.db" {
		t.Fatalf("expected sqlite:app.db, got %q", got)
	}
	if got := config.Get("db.pool.max"); got != 10 {
		t.Fatalf("expected 10, got %v", got)
	}
	if got := config.String("scalar.nested.val"); got != "deep" {
		t.Fatalf("expected deep, got %q", got)
	}

	// Missing keys: with and without default
	if got := config.Get("does.not.exist"); got != nil {
		t.Fatalf("expected nil, got %v", got)
	}
	if got := config.Get("does.not.exist", "def"); got != "def" {
		t.Fatalf("expected def, got %v", got)
	}

	// Traversing through a non-map leaf: with and without default
	if got := config.Get("db.dsn.sub"); got != nil {
		t.Fatalf("expected nil traversing non-map, got %v", got)
	}
	if got := config.Get("db.dsn.sub", "fallback"); got != "fallback" {
		t.Fatalf("expected fallback traversing non-map, got %v", got)
	}

	// String on non-string and missing keys
	if got := config.String("db.pool.max"); got != "" {
		t.Fatalf("expected empty string for non-string key, got %q", got)
	}
	if got := config.String("db.pool.max", "str-def"); got != "str-def" {
		t.Fatalf("expected str-def for non-string key, got %q", got)
	}
	if got := config.String("missing.key", "fallback-str"); got != "fallback-str" {
		t.Fatalf("expected fallback-str, got %q", got)
	}
}

func TestMaskMiddleAndPartlyMaskedEnv(t *testing.T) {
	for in, want := range map[string]string{
		"":                     "••••••••",
		"short":                "••••••••",
		"1234567":              "••••••••",
		"12345678":             "12••••••••78",
		"abcdefghijklmno":      "ab••••••••no",
		"sk_live_abcdef123f9a": "sk_l••••••••3f9a",
		// By character, not byte: "é" and "✓" are never cut in half
		"ééééééééé":          "éé••••••••éé",
		"✓✓abcdefghijklmn✓✓": "✓✓ab••••••••mn✓✓",
	} {
		if got := config.MaskMiddle(in); got != want {
			t.Errorf("MaskMiddle(%q) = %q, want %q", in, got, want)
		}
	}

	const secret = "sk_live_51HxQ_full_secret_value_3f9a"
	tmp := t.TempDir()
	envFile := filepath.Join(tmp, ".env")
	content := "LYN_PM_API_KEY=" + secret + "\nLYN_PM_PLAIN=hello\nLYN_PM_DB_URL=postgres://app:hunter2pass@db/main\n"
	if err := os.WriteFile(envFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"LYN_PM_API_KEY", "LYN_PM_PLAIN", "LYN_PM_DB_URL"} {
		k := k
		t.Cleanup(func() { _ = os.Unsetenv(k) })
	}
	if err := config.LoadEnv(envFile); err != nil {
		t.Fatal(err)
	}
	got := map[string]config.EnvEntry{}
	prev := ""
	for _, e := range config.PartlyMaskedEnv() {
		if e.Key < prev {
			t.Fatalf("PartlyMaskedEnv not sorted: %q after %q", e.Key, prev)
		}
		prev = e.Key
		got[e.Key] = e
	}
	if e := got["LYN_PM_API_KEY"]; !e.Masked || e.Value != "sk_l••••••••3f9a" {
		t.Fatalf("secret entry = %+v", e)
	}
	if e := got["LYN_PM_PLAIN"]; e.Masked || e.Value != "hello" {
		t.Fatalf("plain entry = %+v", e)
	}
	if e := got["LYN_PM_DB_URL"]; !e.Masked || e.Value != "postgres://app:••••••••@db/main" {
		t.Fatalf("URL password entry = %+v", e)
	}
	if v, ok := config.LoadedEnv("LYN_PM_API_KEY"); !ok || v != secret {
		t.Fatalf("LoadedEnv = %q, %v", v, ok)
	}
	t.Setenv("LYN_PM_PROCESS_ONLY", "from-process")
	if got := config.SecretValues(); !slices.Contains(got, secret) || !slices.IsSortedFunc(got, func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) }) {
		t.Fatalf("SecretValues = %q", got)
	}
	if _, ok := config.LoadedEnv("LYN_PM_PROCESS_ONLY"); ok {
		t.Fatal("LoadedEnv must not read the process environment")
	}
	// The old API is unchanged
	if config.MaskedEnv()["LYN_PM_API_KEY"] != "••••••••" {
		t.Fatal("MaskedEnv changed")
	}
}

// A setting that is a folder is in the message of each error in its files: it is no secret.
func TestAFolderIsNoSecret(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "secret.key")
	env := filepath.Join(dir, ".env")
	if err := errors.Join(os.WriteFile(file, nil, 0o600), os.WriteFile(env, []byte("X_KEY_DIR="+dir+"\nX_KEY_FILE="+file+"\nX_SECRET=/no/such/folder\n"), 0o600), config.LoadEnv(env)); err != nil {
		t.Fatal(err)
	}
	got := config.SecretValues()
	if slices.Contains(got, dir) || !slices.Contains(got, file) || !slices.Contains(got, "/no/such/folder") {
		t.Errorf("secrets: %q", got)
	}
}
