package main

import (
	"flag"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
	"github.com/venkatsowrirajan/agent-kernel/internal/testenv"
)

// Every supervise flag either overrides a fingerprinted setting or is
// flag-only, so a flag added or dropped from the map shows up here.
func TestFingerprintFlags(t *testing.T) {
	names := map[string]bool{}
	for _, s := range supervisor.FingerprintSettings {
		names[s.Name] = true
	}
	flagOnly := []string{"interval", "notify-timeout", "deliver-timeout", "prep-timeout", "follow-every", "restart", "restart-wait"}
	fs, _, _ := superviseFlags()
	n := 0
	fs.VisitAll(func(f *flag.Flag) {
		n++
		name, ok := fingerprintFlags[f.Name]
		switch {
		case ok && !names[name]:
			t.Errorf("-%s records %s, which isn't fingerprinted", f.Name, name)
		case !ok && !slices.Contains(flagOnly, f.Name):
			t.Errorf("-%s overrides no fingerprinted setting and isn't known to be flag-only", f.Name)
		}
	})
	if n != len(fingerprintFlags)+len(flagOnly) {
		t.Errorf("%d flags, want %d", n, len(fingerprintFlags)+len(flagOnly))
	}
}

// Flags given to ak supervise override their variables in the fingerprint
// and are marked as flags. Flags left out keep the environment's value,
// unmarked.
func TestFlagFingerprint(t *testing.T) {
	fs, _, _ := superviseFlags()
	if err := fs.Parse([]string{"-session-backend", "hc", "-allow-unverified", "-notify-cmd", "notify-me"}); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"AK_SESSION_BACKEND": "tmux", "AK_CLAUDE": "/opt/claude"}
	fp := flagFingerprint(fs, func(k string) string { return env[k] }, t.TempDir(), "/ak")
	slices.Sort(fp.Flags)
	if fp.Env["AK_SESSION_BACKEND"] != "hc" || fp.Env["AK_ALLOW_UNVERIFIED"] != "1" || fp.Env["AK_CLAUDE"] != "/opt/claude" ||
		fp.Env["AK_NOTIFY_CMD"] == "" || fp.Env["AK_NOTIFY_CMD"] == "notify-me" ||
		!slices.Equal(fp.Flags, []string{"AK_ALLOW_UNVERIFIED", "AK_NOTIFY_CMD", "AK_SESSION_BACKEND"}) {
		t.Fatalf("fingerprint: %+v", fp)
	}
}

// The captain's setup reads the build a new supervisor would run on each
// check, so a rebuild during the session shows. AK_BIN pins it instead, and
// then it isn't the plugin's build that `ak supervise -restart` moves onto.
func TestSetupCurrentFollowsRebuild(t *testing.T) {
	h := testenv.NewHome(t)
	bindir := filepath.Join(h.Dir, "bin")
	os.MkdirAll(bindir, 0o755)
	home, _ := filepath.EvalSymlinks(h.Dir)
	bindir = filepath.Join(home, "bin")
	for _, b := range []string{"ak.1", "ak.2"} {
		os.WriteFile(filepath.Join(bindir, b), []byte("#!/bin/sh\n"), 0o755)
	}
	point := func(target string) {
		os.Remove(filepath.Join(bindir, "ak"))
		if err := os.Symlink(target, filepath.Join(bindir, "ak")); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("AK_BIN", "")
	point("ak.1")
	self := filepath.Join(bindir, "ak.1")
	s := newSetup(home, "tmux", self)
	if c := s.Current(); c.Bin != filepath.Join(bindir, "ak.1") || !c.Managed {
		t.Fatalf("first: %+v", c)
	}
	point("ak.2")
	if c := s.Current(); c.Bin != filepath.Join(bindir, "ak.2") || !c.Managed {
		t.Fatalf("after a rebuild: %+v", c)
	}
	t.Setenv("AK_BIN", self)
	if c := s.Current(); c.Bin != self || c.Managed {
		t.Fatalf("with AK_BIN: %+v", c)
	}
	h.CheckDB(t, supervisor.DBPath(home))
}
