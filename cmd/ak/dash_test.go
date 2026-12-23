package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// With -open, ak dash hands the browser only a file path, never the token,
// prints no token when the browser opened, removes the
// redirect page when it stops before anyone logged in, and prints the
// address when the browser couldn't open.
func TestDashOpenCleansUpAndPrintsOnlyOnFailure(t *testing.T) {
	t.Setenv("AK_HOME", t.TempDir())
	paths := make(chan string, 1)
	var out strings.Builder
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runDash(ctx, []string{"-open"}, func(a []string) error {
			if strings.Contains(strings.Join(a, " "), "/login?t=") {
				t.Errorf("argv %q carries the token", a)
			}
			paths <- a[len(a)-1]
			return nil
		}, &out)
	}()
	var path string
	select {
	case path = <-paths:
	case <-time.After(10 * time.Second):
		t.Fatal("ak dash -open never launched a browser")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("redirect page: %v", err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("redirect page outlived ak dash: %v", err)
	}
	if strings.Contains(out.String(), "/login?t=") {
		t.Fatalf("printed the token although the browser opened:\n%s", out.String())
	}

	var out2 strings.Builder
	ctx2, cancel2 := context.WithCancel(t.Context())
	cancel2()
	if err := runDash(ctx2, []string{"-open"}, func([]string) error { return errors.New("no browser") }, &out2); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out2.String(), "/login?t=") {
		t.Fatalf("didn't print the address when the browser failed:\n%s", out2.String())
	}
}
