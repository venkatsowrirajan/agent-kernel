package goenv

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func fakeRoot(t *testing.T, cpuMax string) string {
	t.Helper()
	root := t.TempDir()
	put := func(name, s string) {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("proc/self/cgroup", "0::/lab\n")
	if cpuMax != "" {
		put("sys/fs/cgroup/lab/cpu.max", cpuMax)
	}
	return root
}

func TestFromEnv(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string { return map[string]string{PVar: v}[k] }
	}
	for _, c := range []struct {
		p, cpuMax string
		want      Settings
	}{
		{"", "1500000 100000\n", Settings{P: 6, Procs: 15}},
		{"5", "1450000 100000\n", Settings{P: 5, Procs: 15}}, // rounds up
		{"0", "max 100000\n", Settings{}},
		{" 2 ", "", Settings{P: 2}},
	} {
		got, err := FromEnv(env(c.p), fakeRoot(t, c.cpuMax))
		if err != nil || got != c.want {
			t.Errorf("AK_GO_P=%q cpu.max=%q: %+v %v, want %+v", c.p, c.cpuMax, got, err, c.want)
		}
	}
	for _, bad := range []string{"-1", "x", "1.5"} {
		if _, err := FromEnv(env(bad), t.TempDir()); err == nil || !strings.Contains(err.Error(), PVar) {
			t.Errorf("AK_GO_P=%q: %v", bad, err)
		}
	}
	if q := CPUQuota(t.TempDir()); q != 0 {
		t.Errorf("no cgroup: %v", q)
	}
}

func TestFlags(t *testing.T) {
	s := Settings{P: 4}
	for in, want := range map[string]string{"": "-p=4", "-mod=vendor": "-p=4 -mod=vendor", " -mod=vendor  -tags=x ": "-p=4 -mod=vendor  -tags=x"} {
		if got, ok := s.Flags(in); !ok || got != want {
			t.Errorf("Flags(%q) = %q %v, want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"-p=8", "-mod=vendor -p=2", "--p=3"} {
		if got, ok := s.Flags(in); ok {
			t.Errorf("Flags(%q) = %q, want it left alone", in, got)
		}
	}
	if _, ok := (Settings{}).Flags(""); ok {
		t.Error("P 0 sets -p")
	}
}

// goEnvFile writes a go env file holding goflags and points GOENV at it.
func goEnvFile(t *testing.T, goflags string) []string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go on PATH")
	}
	p := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(p, []byte("GOFLAGS="+goflags+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return []string{"GOENV=" + p}
}

func TestEnv(t *testing.T) {
	s := Settings{P: 4, Procs: 15}
	base := append(slices.Clone(os.Environ()), "GOFLAGS=", "GOMAXPROCS=")
	for _, c := range []struct {
		name string
		env  []string
		want []string
	}{
		{"nothing set", []string{"GOENV=off"}, []string{"GOFLAGS=-p=4", "GOMAXPROCS=15"}},
		{"env flags kept", []string{"GOENV=off", "GOFLAGS=-mod=vendor"}, []string{"GOFLAGS=-p=4 -mod=vendor", "GOMAXPROCS=15"}},
		{"env -p wins", []string{"GOENV=off", "GOFLAGS=-p=9", "GOMAXPROCS=2"}, nil},
		{"file flags kept", goEnvFile(t, "-tags=x"), []string{"GOFLAGS=-p=4 -tags=x", "GOMAXPROCS=15"}},
		{"file -p wins", goEnvFile(t, "-p=2"), []string{"GOMAXPROCS=15"}},
	} {
		if got := s.Env(context.Background(), append(slices.Clone(base), c.env...), t.TempDir()); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if got := (Settings{}).Env(context.Background(), base, t.TempDir()); got != nil {
		t.Errorf("zero settings: %q", got)
	}
}

// The launch script lines do what Env does.
func TestScript(t *testing.T) {
	s := Settings{P: 4, Procs: 15}
	run := func(env ...string) string {
		cmd := exec.Command("/bin/sh", "-c", s.Script()+`printf '%s|%s' "$GOFLAGS" "$GOMAXPROCS"`)
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}, env...)
		b, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v\n%s", err, s.Script())
		}
		return string(b)
	}
	for _, c := range []struct {
		name string
		env  []string
		want string
	}{
		{"nothing set", []string{"GOENV=off"}, "-p=4|15"},
		{"env flags kept", []string{"GOENV=off", "GOFLAGS=-mod=vendor"}, "-p=4 -mod=vendor|15"},
		{"env -p wins", []string{"GOENV=off", "GOFLAGS=-mod=vendor -p=9", "GOMAXPROCS=2"}, "-mod=vendor -p=9|2"},
		{"env --p wins", []string{"GOENV=off", "GOFLAGS=--p=3"}, "--p=3|15"},
		{"file flags kept", goEnvFile(t, "-tags=x"), "-p=4 -tags=x|15"},
		{"file -p wins", goEnvFile(t, "-p=2"), "|15"},
		{"no go", []string{"PATH=/nonexistent", "GOFLAGS=-mod=vendor"}, "-p=4 -mod=vendor|15"},
	} {
		if got := run(c.env...); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if (Settings{}).Script() != "" {
		t.Error("zero settings write lines")
	}
}
