package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lyn-framework/lyn-go/src/config"
)

// Finding 12: .env quirks.
func TestParseEnvQuotingAndExpansionPrecedence(t *testing.T) {
	t.Setenv("LYN_T_HOST", "prod-db")
	src := "LYN_T_HOST=localhost\n" +
		"DB_URL=postgres://${LYN_T_HOST}/app\n" +
		"SINGLE='${LYN_T_HOST} $HOME \\n'\n" +
		"DOUBLE=\"${LYN_T_HOST}\"\n" +
		"BROKEN=\"oops\n" +
		"AFTER=2\n" +
		"export ALSO=3\n" +
		"BROKEN_SINGLE='no end ${LYN_T_HOST}\n" +
		"PEM=\"-----BEGIN KEY-----\nMIIBOgIBAAJBAKj34GkxFhD9==\nAbC=\n-----END KEY-----\"\n" +
		"OPEN=\"x\n" +
		"EMPTY=\n" +
		"LAST=ok\n" +
		"TAIL=\"never closed\nstill not\n"
	m := config.ParseEnv(src)
	want := map[string]string{
		"DB_URL":        "postgres://prod-db/app",
		"SINGLE":        `${LYN_T_HOST} $HOME \n`,
		"DOUBLE":        "prod-db",
		"BROKEN":        `"oops`,
		"AFTER":         "2",
		"ALSO":          "3",
		"BROKEN_SINGLE": `'no end ${LYN_T_HOST}`,
		"PEM":           "-----BEGIN KEY-----\nMIIBOgIBAAJBAKj34GkxFhD9==\nAbC=\n-----END KEY-----",
		"LAST":          "ok",
		"OPEN":          `"x`,
		"EMPTY":         "",
		"TAIL":          `"never closed`,
	}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s = %q, want %q", k, m[k], v)
		}
	}
	// Empty OS values do not override the file (matches Env()).
	t.Setenv("LYN_T_EMPTY", "")
	if got := config.ParseEnv("LYN_T_EMPTY=file\nX=${LYN_T_EMPTY}")["X"]; got != "file" {
		t.Fatalf("expected file value for empty OS var, got %q", got)
	}
}

// Finding 11: MaskedEnv hides passwords, keys and URL credentials.
func TestMaskedEnvCoversCommonSecretNames(t *testing.T) {
	tmp := t.TempDir()
	t.Chdir(tmp)
	vars := map[string]string{
		"LYN_M_DB_PASS":      "hunter2",
		"LYN_M_SMTP_PASS":    "smtp-pw",
		"LYN_M_DB_PWD":       "pwd",
		"LYN_M_STRIPE_SK":    "sk_live_123",
		"SK_LIVE_LYN_M":      "sk_live_456",
		"LYN_M_HASH_SALT":    "salty",
		"LYN_M_GITHUB_PAT":   "ghp_x",
		"LYN_M_DATABASE_URL": "postgres://app:s3cr3t@db.internal:5432/main?sslmode=require",
		"LYN_M_REDIS_URL":    "redis://:r3d1s@cache:6379/0",
		"LYN_M_DB_CONN":      "app:my-pw@tcp(db:3306)/main",
		"LYN_M_PUBLIC_URL":   "https://user@example.com/x",
		"LYN_M_APP_NAME":     "Lyn",
		"LYN_M_SKIP_TESTS":   "true",
	}
	content := ""
	for k, v := range vars {
		_ = os.Unsetenv(k)
		k := k
		t.Cleanup(func() { _ = os.Unsetenv(k) })
		content += k + "=" + v + "\n"
	}
	if err := os.WriteFile(filepath.Join(tmp, ".env"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.LoadEnv(); err != nil {
		t.Fatal(err)
	}
	masked := config.MaskedEnv()
	for _, k := range []string{"LYN_M_DB_PASS", "LYN_M_SMTP_PASS", "LYN_M_DB_PWD", "LYN_M_STRIPE_SK", "SK_LIVE_LYN_M", "LYN_M_HASH_SALT", "LYN_M_GITHUB_PAT"} {
		if masked[k] != "••••••••" {
			t.Errorf("%s not masked: %q", k, masked[k])
		}
	}
	for k, want := range map[string]string{
		"LYN_M_DATABASE_URL": "postgres://app:••••••••@db.internal:5432/main?sslmode=require",
		"LYN_M_REDIS_URL":    "redis://:••••••••@cache:6379/0",
		"LYN_M_DB_CONN":      "app:••••••••@tcp(db:3306)/main",
		"LYN_M_PUBLIC_URL":   "https://user@example.com/x",
		"LYN_M_APP_NAME":     "Lyn",
		"LYN_M_SKIP_TESTS":   "true",
	} {
		if masked[k] != want {
			t.Errorf("%s = %q, want %q", k, masked[k], want)
		}
	}
	for in, want := range map[string]string{
		"http://example.com":       "http://example.com",
		"amqp://u:p@ss@mq/v?x=a@b": "amqp://u:••••••••@mq/v?x=a@b",
		"::not a url://x:y@z":      "::not a url://x:y@z",
		"plain text with a@b":      "plain text with a@b",
		"mailto:someone@example":   "mailto:••••••••@example",
	} {
		if got := config.MaskCredentials(in); got != want {
			t.Errorf("MaskCredentials(%q) = %q, want %q", in, got, want)
		}
	}
}
