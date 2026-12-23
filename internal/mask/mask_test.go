package mask

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/lynjsx/lyn-go/src/config"
)

func TestSecrets(t *testing.T) {
	const pw = "S3cr/et@1"
	for text, want := range map[string]string{
		"":                 "",
		"no such table: t": "no such table: t",
		"redis://app:" + pw + "@cache.internal/0 refused": "redis://" + Text + "@cache.internal/0 refused",
		"dial app:" + pw + "@127.0.0.1:6379: refused":     "dial " + Text + "@127.0.0.1:6379: refused",
		"dial :" + pw + "@127.0.0.1:6379":                 "dial " + Text + "@127.0.0.1:6379",
		"smtp://user@mail.example.com":                    "smtp://" + Text + "@mail.example.com",
		"a postgres://a:b@c and mysql://d:e@f":            "a postgres://" + Text + "@c and mysql://" + Text + "@f",
		"to ann@example.com: no such user":                "to ann@example.com: no such user",
		"see http://localhost:8080/a":                     "see http://localhost:8080/a",
		`host=db password=` + pw + ` user=app`:            `host=db password=` + Text + ` user=app`,
		`Password = "a b", pwd='c d';passwd=e`:            `Password = ` + Text + `, pwd=` + Text + `;passwd=` + Text,
		`password authentication failed for user "shop"`:  `password authentication failed for user "shop"`,
		// (lyn-php's cases)
		"REDISS+SRV://u:p@h and mysql://v:q@i":                          "REDISS+SRV://" + Text + "@h and mysql://" + Text + "@i",
		"(app:" + pw + "@cache.internal:6379/0)":                        "(" + Text + "@cache.internal:6379/0)",
		"dsn=app:S3cr@db/shop,next":                                     "dsn=" + Text + "@db/shop,next",
		"for ':S3cr@cache'\tand `u:p@h`":                                "for '" + Text + "@cache'\tand `" + Text + "@h`",
		"jdbc:mysql://u:p@h":                                            "jdbc:mysql://" + Text + "@h",
		`{"dsn":"app:S3cr@db","to":"x"}`:                                `{"dsn":"` + Text + `@db","to":"x"}`,
		`{"id":7,"to":"ann@x.example"}`:                                 `{"id":7,"to":"ann@x.example"}`,
		`dsn=':secret@host'`:                                            `dsn='` + Text + `@host'`,
		`{\"id\":7,\"to\":\"ann@x.example\"}`:                           `{\"id\":7,\"to\":\"ann@x.example\"}`,
		`{"dsn":"app:pw@db"}`:                                           `{"dsn":"` + Text + `@db"}`,
		`{"to":"ann@x.example"}`:                                        `{"to":"ann@x.example"}`,
		"to: ann@x.example, npm:@scope/x, @1:2, 12:30 @ home, a:b, x:@": "to: ann@x.example, npm:@scope/x, @1:2, 12:30 @ home, a:b, x:@",
		"do/main:pw@h":                                                  Text + "@h",
		"bytes \xff\xfe here":                                           "bytes \uFFFD here",
	} {
		if got := Secrets(text); got != want {
			t.Errorf("%q\n is %q\nnot %q", text, got, want)
		}
	}
}

// Long words take no time.
func TestLongWords(t *testing.T) {
	since := time.Now()
	for _, odd := range []string{strings.Repeat("a:", 32_000), strings.Repeat("a-", 32_000) + "@", strings.Repeat(`":"`, 21_000) + "@", strings.Repeat("@", 64_000), strings.Repeat("://", 21_000) + "@"} {
		Message(odd)
	}
	if took := time.Since(since); took > 2*time.Second {
		t.Error(took)
	}
}

func TestSecretsOfTheSettings(t *testing.T) {
	const value = "k/9 +@secret"
	file := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(file, []byte("LYN_MASK_TEST_KEY=\""+value+"\"\nLYN_MASK_TEST_SECRET=abc\nLYN_MASK_TEST_NAME=Shoppe\nLYN_MASK_TEST_TOKEN=\"k/9 +@secret and more\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"KEY", "SECRET", "NAME", "TOKEN"} {
		t.Setenv("LYN_MASK_TEST_"+name, "")
		_ = os.Unsetenv("LYN_MASK_TEST_" + name)
	}
	if err := config.LoadEnv(file); err != nil {
		t.Fatal(err)
	}
	got := Secrets(strings.Join([]string{value, url.QueryEscape(value), url.PathEscape(value), "abc", "Shoppe", value + " and more"}, "|"))
	if want := strings.Join([]string{Text, Text, Text, "abc", "Shoppe", Text}, "|"); got != want {
		t.Errorf("%q, not %q", got, want)
	}
}

func TestMessage(t *testing.T) {
	if got := Message(strings.Repeat("ö", 1001)); got != strings.Repeat("ö", 1000)+"…" {
		t.Errorf("%d characters", utf8.RuneCountInString(got))
	}
	if got := Message(strings.Repeat("x", 1000)); len(got) != 1000 {
		t.Errorf("exactly 1,000: %d", len(got))
	}
	// 20 MB cost no more than what is looked at
	if got := Message(strings.Repeat("\xff", 20<<20)); got != "\uFFFD…" {
		t.Errorf("%.20q", got)
	}
}

func TestCuts(t *testing.T) {
	for _, c := range []struct {
		text  string
		limit int
		start string
		cut   bool
	}{
		{"abc", 3, "abc", false}, {"abcd", 3, "abc…", true}, {"", 0, "", false}, {"a", 0, "…", true},
		{"ab😀", 6, "ab😀", false}, {"ab😀", 5, "ab…", true}, {"ab😀cdefgh", 4, "ab…", true}, {"\xffabc", 4, "\uFFFDa…", true},
		{"a\xff\xff\xff\xff", 4, "a\uFFFD…", true}, {"a\xff", 2, "a…", true}, // (its replacement is longer than it)
	} {
		if start, cut := Start(c.text, c.limit); start != c.start || cut != c.cut {
			t.Errorf("Start(%q, %d) = %q %v, not %q %v", c.text, c.limit, start, cut, c.start, c.cut)
		}
	}
	for _, c := range []struct {
		text string
		n    int
		want string
	}{{"öä", 2, "öä"}, {"öäü", 2, "öä…"}, {"öäü", 0, "…"}, {"", 0, ""}, {"ab", 5, "ab"}} {
		if got := Cut(c.text, c.n); got != c.want {
			t.Errorf("Cut(%q, %d) = %q, not %q", c.text, c.n, got, c.want)
		}
	}
	if got := CutBytes("öä", 3); got != "ö…" {
		t.Errorf("CutBytes = %q", got)
	}
}
