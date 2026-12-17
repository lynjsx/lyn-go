package config

import (
	"strings"
	"testing"
)

// H-40: passwords with characters that don't belong in a URL, or with an "@", were shown.
func TestH40CredentialsAreMaskedInUnusualURLs(t *testing.T) {
	for _, in := range []string{
		"postgres://app:hunter%zz2@db/x",
		"postgres://app:hun ter2@db/x",
		"redis://:hunter^2@cache:bad/0",
		"app:p@hunter2@tcp(db:3306)/x",
	} {
		if out := MaskCredentials(in); strings.Contains(out, "hun") || strings.Contains(out, "ter2") {
			t.Errorf("MaskCredentials(%q) = %q", in, out)
		}
	}
	for _, in := range []string{"https://example.com/a?b=c", "12:30", "see http://x.y/ or mail a@b.c"} {
		if out := MaskCredentials(in); out != in {
			t.Errorf("MaskCredentials(%q) = %q", in, out)
		}
	}
}
