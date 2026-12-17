package cache

import (
	"bufio"
	"strings"
	"testing"
)

// H-36: a reply's announced size must not decide how much memory is reserved, or crash the process.
func TestH36RedisReplySizesAreBounded(t *testing.T) {
	read := map[string]func(*bufio.Reader) error{
		"value": func(r *bufio.Reader) error { _, err := readRESPValue(r); return err },
		"reply": func(r *bufio.Reader) error { _, _, err := readRESPReply(r); return err },
	}
	for name, fn := range read {
		for _, reply := range []string{"$9223372036854775807\r\n", "*9223372036854775807\r\n"} {
			if name == "reply" && reply[0] == '*' {
				continue // readRESPReply returns array headers as they are
			}
			func() {
				defer func() {
					if p := recover(); p != nil {
						t.Errorf("%s %q: panic: %v", name, reply, p)
					}
				}()
				if err := fn(bufio.NewReader(strings.NewReader(reply))); err == nil {
					t.Errorf("%s %q: accepted", name, reply)
				}
			}()
		}
	}
	if _, err := readRESPValue(bufio.NewReader(strings.NewReader(strings.Repeat("*1\r\n", 100000)))); err == nil || !strings.Contains(err.Error(), "nested") {
		t.Errorf("100000 nested arrays: %v", err)
	}
}
