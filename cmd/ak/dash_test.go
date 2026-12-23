package main

import (
	"os"
	"strings"
	"testing"
)

// ak dash -open hands the browser only a file path: the start token stays
// in a 0600 file under the ak home, never in any process's argv.
func TestDashOpenKeepsTokenOutOfArgv(t *testing.T) {
	h := t.TempDir()
	url := "http://127.0.0.1:1/login?t=0123456789abcdef"
	var argv []string
	o, err := openBrowser(h, url, func(a []string) error { argv = a; return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer o.Remove()
	if len(argv) == 0 || argv[len(argv)-1] != o.Path {
		t.Fatalf("argv = %q, want the redirect page's path last", argv)
	}
	if strings.Contains(strings.Join(argv, " "), "0123456789abcdef") {
		t.Fatalf("argv %q carries the token", argv)
	}
	b, err := os.ReadFile(o.Path)
	if err != nil || !strings.Contains(string(b), "0123456789abcdef") {
		t.Fatalf("redirect page: %v\n%s", err, b)
	}
	if st, _ := os.Stat(o.Path); st.Mode().Perm() != 0o600 {
		t.Fatalf("redirect page mode %v", st.Mode())
	}
}
