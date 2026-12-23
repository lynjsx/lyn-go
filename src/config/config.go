package config

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

var (
	envMu      sync.RWMutex
	envFailed  = map[string]bool{} // the .env files that are there and couldn't be read
	loadedEnv  = map[string]string{}
	cfgMu      sync.RWMutex
	cfgValues  = map[string]any{}
	secretMask = regexp.MustCompile(`(?i)(secret|pass|pwd|token|key|salt|private|dsn|credential|cert|auth|signature|cookie|session|(^|_)sk(_|$)|(^|_)pat(_|$))`)
	varExpand  = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)
	// assignLine recognises a new `KEY=value` (or upper-case `KEY=`) assignment while scanning a
	// quoted multi-line value, without matching base64 bodies such as PEM lines ending in "=" or "==".
	assignLine = regexp.MustCompile(`^\s*(export\s+)?([A-Za-z_][A-Za-z0-9_.]*\s*=[^=]|[A-Z_][A-Z0-9_]*=\s*$)`)
	// userinfoDSN matches "user:password@" credentials in non-URL DSNs (e.g. MySQL "u:p@tcp(h)/db").
	userinfoDSN = regexp.MustCompile(`^([^:@/\s]+):(\S+)@`)
	// userinfoURL finds the password in a URL that net/url can't parse, such as one with a raw "%" or space.
	userinfoURL = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://[^:@/?#]*:(.+)@`)
)

// maskValue is shown instead of secrets in MaskedEnv.
const maskValue = "••••••••"

// LoadEnv loads one or more `.env` files into the process environment. A variable that is set there already keeps its
// value. A file that isn't there is skipped.
//
// A file that is there and can't be read may say that this is production, so from then on EnvUnreadable is true and
// lyn.IsProduction too, unless a variable says that this is development. LoadEnv logs why, for apps that ignore its error.
func LoadEnv(paths ...string) error {
	if len(paths) == 0 {
		paths = []string{".env"}
	}
	for _, p := range paths {
		text, found, err := readEnvFile(p)
		envMu.Lock()
		if err != nil {
			envFailed[p] = true
			envMu.Unlock()
			log.Printf("lyn: the .env file can't be read, so the app runs as in production: %v", err)
			return err
		}
		delete(envFailed, p)
		if !found {
			envMu.Unlock()
			continue
		}
		for k, v := range ParseEnv(text) {
			loadedEnv[k] = v
			if _, exists := os.LookupEnv(k); !exists {
				_ = os.Setenv(k, v)
			}
		}
		envMu.Unlock()
	}
	return nil
}

// EnvUnreadable reports whether LoadEnv found a file that it couldn't read.
func EnvUnreadable() bool {
	envMu.RLock()
	defer envMu.RUnlock()
	return len(envFailed) > 0
}

// readEnvFile is the text of a .env file: UTF-8, or Latin-1 where it isn't. found is false when there is no such file.
func readEnvFile(path string) (text string, found bool, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if _, linkErr := os.Lstat(path); linkErr == nil {
			return "", true, fmt.Errorf("%s is a link to a file that isn't there", path)
		}
		return "", false, nil
	}
	if err != nil {
		return "", true, err
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if bytes.HasPrefix(data, []byte("\xff\xfe")) || bytes.HasPrefix(data, []byte("\xfe\xff")) || bytes.IndexByte(data, 0) >= 0 {
		return "", true, fmt.Errorf("%s isn't text in UTF-8 (UTF-16, by the look of it): save it as UTF-8", path)
	}
	if utf8.Valid(data) {
		return string(data), true, nil
	}
	runes := make([]rune, len(data))
	for i, b := range data {
		runes[i] = rune(b)
	}
	return string(runes), true, nil
}

// ParseEnv parses `.env` text supporting `export`, single/double/multiline quotes, comments, and `${VAR:-default}` expansion.
//
//   - Single-quoted values are literal: no escapes and no ${VAR} expansion.
//   - Double-quoted values may span lines. An opening quote that is never closed (or whose value
//     would swallow a following `KEY=` line) is treated as a literal to the end of its own line,
//     so later assignments are never lost.
//   - ${VAR} prefers a non-empty real OS environment value (which LoadEnv never overrides), then the
//     value from the same file, then the `:-default`.
func ParseEnv(src string) map[string]string {
	raw := make(map[string]string)
	literal := make(map[string]bool)
	src = strings.TrimPrefix(src, "\ufeff")
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "export"); ok && rest != strings.TrimLeft(rest, " \t") {
			line = strings.TrimLeft(rest, " \t")
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		given := line[eq+1:]
		val := strings.TrimSpace(given)
		delete(literal, key)
		if len(val) >= 1 && (val[0] == '"' || val[0] == '\'') {
			q := val[0]
			if parsed, consumed, ok := parseQuoted(val[1:], q, lines[i+1:]); ok {
				val = parsed
				i += consumed
				if q == '\'' {
					literal[key] = true
				}
			} else {
				// Unterminated: keep the raw text of this line only (quote included), unexpanded.
				val = stripInlineComment(val)
				literal[key] = true
			}
		} else {
			val = stripInlineComment(given)
		}
		raw[key] = val
	}

	// Resolve ${VAR:-fallback} with cycle protection
	out := make(map[string]string, len(raw))
	var resolve func(key string, stack map[string]bool) string
	resolve = func(key string, stack map[string]bool) string {
		if v, ok := out[key]; ok {
			return v
		}
		val, ok := raw[key]
		if !ok {
			return os.Getenv(key)
		}
		if literal[key] {
			out[key] = val
			return val
		}
		if stack[key] {
			return val
		}
		stack[key] = true
		expanded := varExpand.ReplaceAllStringFunc(val, func(m string) string {
			sub := varExpand.FindStringSubmatch(m)
			ref, fallback := sub[1], sub[2]
			// The real environment wins over the file, exactly as LoadEnv applies them.
			if envVal, ok := os.LookupEnv(ref); ok && envVal != "" {
				return envVal
			}
			if refVal := resolve(ref, stack); refVal != "" {
				return refVal
			}
			return fallback
		})
		delete(stack, key)
		if (key == "APP_ENV" || key == "LYN_ENV") && strings.TrimSpace(expanded) == "" {
			expanded = val // APP_ENV=${STAGE} without a STAGE names an environment: it isn't "nothing is set"
		}
		out[key] = expanded
		return expanded
	}
	for k := range raw {
		resolve(k, map[string]bool{})
	}
	return out
}

// stripInlineComment takes a comment off a value without quotes: from a # with a space or tab in front (#fff right
// after the = is a value).
func stripInlineComment(val string) string {
	for i := 1; i < len(val); i++ {
		if val[i] == '#' && (val[i-1] == ' ' || val[i-1] == '\t') {
			return strings.TrimSpace(val[:i])
		}
	}
	return strings.TrimSpace(val)
}

// parseQuoted reads a value opened by quote q. rest is the remainder of the first line and more
// are the following lines. It returns the unquoted value, the number of extra lines consumed and
// ok=false when the quote is never closed before EOF or before a line that starts a new assignment.
func parseQuoted(rest string, q byte, more []string) (string, int, bool) {
	var buf strings.Builder
	consumed := 0
	for {
		for j := 0; j < len(rest); j++ {
			if q == '"' && rest[j] == '\\' && j+1 < len(rest) {
				j++
				switch rest[j] {
				case 'n':
					buf.WriteByte('\n')
				case 'r':
					buf.WriteByte('\r')
				case 't':
					buf.WriteByte('\t')
				default:
					buf.WriteByte(rest[j])
				}
				continue
			}
			if rest[j] == q {
				return buf.String(), consumed, true
			}
			buf.WriteByte(rest[j])
		}
		if consumed >= len(more) || assignLine.MatchString(more[consumed]) {
			return "", 0, false
		}
		buf.WriteByte('\n')
		rest = more[consumed]
		consumed++
	}
}

// Env returns an environment variable string or defaultVal.
func Env(key string, defaultVal ...string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	envMu.RLock()
	if v, ok := loadedEnv[key]; ok && v != "" {
		envMu.RUnlock()
		return v
	}
	envMu.RUnlock()
	if len(defaultVal) > 0 {
		return defaultVal[0]
	}
	return ""
}

// EnvBool parses a boolean environment variable.
func EnvBool(key string, defaultVal bool) bool {
	v := strings.ToLower(strings.TrimSpace(Env(key)))
	if v == "" {
		return defaultVal
	}
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return defaultVal
	}
}

// EnvInt parses an integer environment variable.
func EnvInt(key string, defaultVal int) int {
	v := strings.TrimSpace(Env(key))
	if v == "" {
		return defaultVal
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return defaultVal
	}
	return n
}

// MaskedEnv returns sorted loaded .env entries with sensitive values redacted for Lyn Studio.
func MaskedEnv() map[string]string {
	envMu.RLock()
	defer envMu.RUnlock()
	keys := make([]string, 0, len(loadedEnv))
	for k := range loadedEnv {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if secretMask.MatchString(k) {
			out[k] = maskValue
		} else {
			out[k] = MaskCredentials(loadedEnv[k])
		}
	}
	return out
}

// EnvEntry is one loaded .env variable as Lyn Studio's .env view shows it. Masked says that Value is not the
// full value: the middle of a secret is hidden, or the password of a URL or DSN.
type EnvEntry struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Masked bool   `json:"masked"`
}

// PartlyMaskedEnv returns the loaded .env variables sorted by key for Lyn Studio's .env view. A secret's value
// (same key rule as MaskedEnv) has its middle hidden ("sk_l••••••••3f9a", see MaskMiddle); other values have
// URL and DSN passwords hidden as in MaskCredentials. The full value of a masked entry is never in the result:
// LoadedEnv gives it when asked for.
func PartlyMaskedEnv() []EnvEntry {
	envMu.RLock()
	defer envMu.RUnlock()
	out := make([]EnvEntry, 0, len(loadedEnv))
	for k, v := range loadedEnv {
		e := EnvEntry{Key: k, Value: v}
		if secretMask.MatchString(k) {
			e.Value, e.Masked = MaskMiddle(v), true
		} else if shown := MaskCredentials(v); shown != v {
			e.Value, e.Masked = shown, true
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// MaskMiddle hides the middle of a value and keeps a few characters at each end, so two values can be told
// apart: under 8 characters it is hidden whole, 8 to 15 keep 2 at each end, 16 or more keep 4. It counts
// characters (runes), so a multibyte character is never cut in half.
func MaskMiddle(v string) string {
	r := []rune(v)
	if len(r) < 8 {
		return maskValue
	}
	keep := 2
	if len(r) >= 16 {
		keep = 4
	}
	return string(r[:keep]) + maskValue + string(r[len(r)-keep:])
}

// LoadedEnv returns a value loaded from a .env file by LoadEnv (not the process environment). When several
// files set the key, it is the one loaded last, as Env falls back to.
func LoadedEnv(key string) (string, bool) {
	envMu.RLock()
	defer envMu.RUnlock()
	v, ok := loadedEnv[key]
	return v, ok
}

// SecretValues lists the values loaded from .env files whose name says that they are secret (same key rule as
// MaskedEnv), longest first, for taking them out of texts. A folder is none.
func SecretValues() []string {
	envMu.RLock()
	defer envMu.RUnlock()
	var out []string
	for k, v := range loadedEnv {
		if v != "" && secretMask.MatchString(k) && !isFolder(v) {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

// isFolder reports whether a setting is a folder that is there (KEY_DIR=/srv/app/keys): it stands in the message of each
// error in its files.
func isFolder(value string) bool {
	if !filepath.IsAbs(value) {
		return false
	}
	fi, err := os.Stat(value)
	return err == nil && fi.IsDir()
}

// MaskCredentials hides the password part of URL userinfo ("postgres://app:••••••••@db/x") and
// of "user:password@host" DSNs, leaving the rest of the value readable.
func MaskCredentials(v string) string {
	if strings.Contains(v, "://") {
		if u, err := url.Parse(v); err == nil && u.User != nil {
			if _, hasPass := u.User.Password(); hasPass {
				scheme, rest, _ := strings.Cut(v, "://")
				authority := rest
				if end := strings.IndexAny(rest, "/?#"); end >= 0 {
					authority = rest[:end]
				}
				at := strings.LastIndex(authority, "@") // userinfo ends at the last '@' of the authority
				return scheme + "://" + u.User.Username() + ":" + maskValue + rest[at:]
			}
		} else if err != nil {
			if m := userinfoURL.FindStringSubmatchIndex(v); m != nil {
				return v[:m[2]] + maskValue + v[m[3]:]
			}
		}
		return v
	}
	if m := userinfoDSN.FindStringSubmatchIndex(v); m != nil {
		return v[:m[4]] + maskValue + v[m[5]:]
	}
	return v
}

// Set sets a dot-notation configuration key (e.g. "app.name", "db.dsn").
func Set(path string, val any) {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	parts := strings.Split(path, ".")
	cur := cfgValues
	for i := 0; i < len(parts)-1; i++ {
		next, ok := cur[parts[i]].(map[string]any)
		if !ok {
			next = make(map[string]any)
			cur[parts[i]] = next
		}
		cur = next
	}
	cur[parts[len(parts)-1]] = val
}

// Get retrieves a dot-notation configuration value or defaultVal.
func Get(path string, defaultVal ...any) any {
	cfgMu.RLock()
	defer cfgMu.RUnlock()
	parts := strings.Split(path, ".")
	var cur any = cfgValues
	for _, p := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			if len(defaultVal) > 0 {
				return defaultVal[0]
			}
			return nil
		}
		v, exists := m[p]
		if !exists {
			if len(defaultVal) > 0 {
				return defaultVal[0]
			}
			return nil
		}
		cur = v
	}
	return cur
}

// String retrieves a string configuration value or defaultVal.
func String(path string, defaultVal ...string) string {
	v := Get(path)
	if s, ok := v.(string); ok {
		return s
	}
	if len(defaultVal) > 0 {
		return defaultVal[0]
	}
	return ""
}
