// Package mask takes secrets out of the messages of errors before Lyn Studio shows or keeps them: a driver's message
// can repeat the address it was given, password included. It is the one place that does so.
package mask

import (
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/lynjsx/lyn-go/src/config"
)

// Text stands where a secret was.
const Text = "••••••••"

const (
	messageRunes = 1000
	// More of a message than this isn't even looked at.
	messageBytes = 64 << 10
)

var (
	// Up to the last @ of the word: S3cr/et@1 is a password somebody has. Without a scheme too: app:secret@localhost.
	reAddress  = regexp.MustCompile(`(?i)(?:\b([a-z][a-z0-9+.-]*://)\S*|[^\s:/@"'` + "`" + `(]*:[^\s:]\S*)@`)
	rePassword = regexp.MustCompile(`(?i)\b(password|passwd|pwd)(\s*=\s*)(?:"[^"]*"?|'[^']*'?|[^\s;,&)]+)`)
)

// Message is what Secrets leaves of an error's message, at most 1,000 characters of it.
func Message(message string) string {
	start, _ := Start(message, messageBytes)
	return Cut(Secrets(start), messageRunes)
}

// Secrets returns message without the user and password of an address (also of one that can't be parsed), the values
// of `password=` and the like, and the values of the secret settings of .env.
func Secrets(message string) string {
	message = UTF8(message)
	var pairs []string
	for _, value := range config.SecretValues() { // longest first
		if len(value) < 4 { // (a shorter one is in every text)
			continue
		}
		pairs = append(pairs, value, Text)
		for _, encoded := range []string{url.QueryEscape(value), url.PathEscape(value)} {
			if encoded != value {
				pairs = append(pairs, encoded, Text)
			}
		}
	}
	if len(pairs) > 0 {
		message = strings.NewReplacer(pairs...).Replace(message)
	}
	message = reAddress.ReplaceAllString(message, "${1}"+Text+"@")
	return rePassword.ReplaceAllString(message, "${1}${2}"+Text)
}

// UTF8 returns text with U+FFFD for each run of bytes that isn't UTF-8.
func UTF8(text string) string { return strings.ToValidUTF8(text, "\uFFFD") }

// Start is the start of a text of any origin and size: valid UTF-8, at most limit bytes of it, then … when there was
// more (cut). The rest is never looked at, so a mail of many megabytes costs no more than what is kept of it.
func Start(text string, limit int) (start string, cut bool) {
	head := text
	if len(text) > limit+utf8.UTFMax {
		head = text[:limit+utf8.UTFMax] // (a character that is cut there is behind the limit)
	}
	head = UTF8(head)
	start, cut = CutBytes(head, limit), len(text) > limit || len(head) > limit
	if cut && len(head) <= limit { // (many bytes that aren't UTF-8 are one character)
		start += "…"
	}
	return start, cut
}

// Cut is at most n characters of a text, then … when there was more.
func Cut(text string, n int) string {
	if len(text) <= n {
		return text
	}
	for i := range text {
		if n == 0 {
			return text[:i] + "…"
		}
		n--
	}
	return text
}

// CutBytes is at most n bytes of a UTF-8 text, then … when there was more; no character is cut in half.
func CutBytes(text string, n int) string {
	if len(text) <= n {
		return text
	}
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n] + "…"
}
