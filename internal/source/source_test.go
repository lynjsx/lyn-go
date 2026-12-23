package source

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNames(t *testing.T) {
	for path, want := range map[string][2]string{
		"ui/card.lyng": {"ui/card", "ui/card_lyn.go"}, "ui/card.lgo": {"ui/card", "ui/card_lgo.go"}, "/a.lyng/b.lgo": {"/a.lyng/b", "/a.lyng/b_lgo.go"},
		"two.lyng.lgo": {"two.lyng", "two.lyng_lgo.go"}, "Kärtchen.lgo": {"Kärtchen", "Kärtchen_lgo.go"}, "card_linux.lgo": {"card_linux", "card_linux_lgo.go"},
	} {
		if !Is(path) || Trim(path) != want[0] || GoFile(path) != want[1] || !IsGenerated(filepath.Base(want[1])) {
			t.Errorf("%s: %v %q %q", path, Is(path), Trim(path), GoFile(path))
		}
	}
	for _, path := range []string{"card.go", "card.lyng.bak", "card.lgo~", "card.lgo.txt", "card.lyn-ui.json", "card.LGO", "card.LYNG", "lgo", ".lgo", ".lyng", "ui/.lgo", "cardlgo", "", "x.lgo/"} {
		if Is(path) || Trim(path) != path {
			t.Errorf("%s is no source", path)
		}
	}
	if GoFile("memory") != "memory_lyn.go" || !IsGenerated("lyn_app_gen.go") || IsGenerated("card.go") {
		t.Error("generated names")
	}
}

func TestExisting(t *testing.T) {
	dir := t.TempDir()
	lgo, lyng := filepath.Join(dir, "card.lgo"), filepath.Join(dir, "card.lyng")
	if got := Existing(lyng); got != "" {
		t.Error(got)
	}
	_ = os.WriteFile(lgo, nil, 0o600)
	if Existing(lyng) != lgo || Existing(lgo) != lgo {
		t.Error("the file with the other ending")
	}
	_ = os.WriteFile(lyng, nil, 0o600)
	if Existing(lyng) != lyng || Existing(lgo) != lgo {
		t.Error("the file itself comes first")
	}
	_ = os.WriteFile(filepath.Join(dir, "x"), nil, 0o600)
	if got := Existing(filepath.Join(dir, "x")); got != "" {
		t.Error(got)
	}
}
