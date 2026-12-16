package main

import (
	"io"
	"os"
	"testing"
)

func TestMainExitCodes(t *testing.T) {
	origArgs := os.Args
	origExit := osExit
	origStdout := os.Stdout
	origStderr := os.Stderr
	t.Cleanup(func() {
		os.Args = origArgs
		osExit = origExit
		os.Stdout = origStdout
		os.Stderr = origStderr
	})

	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	os.Stdout = devNull
	os.Stderr = devNull

	var gotCode int
	osExit = func(code int) {
		gotCode = code
	}

	os.Args = []string{"lyn", "help"}
	main()
	if gotCode != 0 {
		t.Fatalf("expected exit code 0 for help, got %d", gotCode)
	}

	os.Args = []string{"lyn", "unknown-subcommand"}
	main()
	if gotCode != 1 {
		t.Fatalf("expected exit code 1 for unknown command, got %d", gotCode)
	}

	// Capture stdout briefly to verify usage output via main()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	os.Args = []string{"lyn"}
	main()
	_ = w.Close()
	out, _ := io.ReadAll(r)
	_ = r.Close()
	if gotCode != 0 || len(out) == 0 {
		t.Fatalf("expected usage output and exit 0, got code=%d len=%d", gotCode, len(out))
	}
}
