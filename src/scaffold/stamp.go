package scaffold

import (
	"os"
	"regexp"
	"strings"
	"time"
)

const migrationStamp = "2006_01_02_150405"

var (
	now = time.Now
	// 2026_12_24_153000_create_posts, and 20261224_153000_create_posts of older versions
	reMigrationStamp = regexp.MustCompile(`^(\d{4})_?(\d\d)_?(\d\d)_(\d{6})_`)
)

// MigrationStamp begins the name of the next migration in dir: the time in UTC, or a second after the newest migration
// there when the time isn't later. Migrations run in the order of their names, so this is the order they were made in.
func MigrationStamp(dir string) string {
	at := now().UTC().Truncate(time.Second)
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		m := reMigrationStamp.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		if made, err := time.Parse(migrationStamp, strings.Join(m[1:], "_")); err == nil && !at.After(made) {
			at = made.Add(time.Second)
		}
	}
	return at.Format(migrationStamp)
}
