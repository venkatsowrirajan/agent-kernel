// Package goenv caps the Go builds that workers and lane checks run, so many
// lanes' go commands don't each compile at one package per host CPU at once.
// It also reads the cgroup CPU quota the cap's GOMAXPROCS comes from.
package goenv

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// PVar sets how many packages a go command builds at once (go's -p). 0 sets
// nothing.
const PVar = "AK_GO_P"

// DefaultP is the -p used when PVar is unset. On a 15-CPU cgroup, a cold
// build of this repo took 17.8s at -p=4 against 17.5s at -p=15, and -p=2 cost
// 40% more. A full go test ./... took 460s at -p=4 against 364s at -p=15,
// since -p also caps how many test binaries run at once. 6 sits between, and
// wasn't measured on its own.
const DefaultP = 6

// Settings are what workers' and checks' go commands get.
type Settings struct {
	// P is the -p put first in GOFLAGS, 0 for none.
	P int
	// Procs is the GOMAXPROCS given when it is unset, 0 for none.
	Procs int
	// ProcCap is how many tasks each run and check may have at once, in a
	// user namespace of its own (see package contain), 0 for no cap. It
	// rides here because these settings already reach every worker launch
	// and every check.
	ProcCap int
}

// FromEnv reads PVar with getenv and the CPU quota of the cgroup under
// root. A PVar that isn't a whole number, 0 or more, is an error.
func FromEnv(getenv func(string) string, root string) (Settings, error) {
	s := Settings{P: DefaultP, Procs: int(math.Ceil(CPUQuota(root)))}
	if v := strings.TrimSpace(getenv(PVar)); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return s, fmt.Errorf("%s: want a whole number, 0 or more, got %q", PVar, v)
		}
		s.P = n
	}
	return s, nil
}

// CgroupDir is this process's cgroup v2 directory under root, relative to
// root, or "" if it isn't in one.
func CgroupDir(root string) string {
	s, ok := read(root, "proc/self/cgroup")
	if !ok {
		return ""
	}
	for line := range strings.SplitSeq(s, "\n") {
		if path, ok := strings.CutPrefix(line, "0::"); ok {
			return filepath.Join("sys/fs/cgroup", filepath.Clean("/"+path))
		}
	}
	return ""
}

// CPUQuota is the cgroup's CPU quota in CPUs (cpu.max's quota over its
// period), or 0 when it has none or it can't be read.
func CPUQuota(root string) float64 {
	dir := CgroupDir(root)
	if dir == "" {
		return 0
	}
	s, ok := read(root, filepath.Join(dir, "cpu.max"))
	f := strings.Fields(s)
	if !ok || len(f) != 2 || f[0] == "max" {
		return 0
	}
	quota, err1 := strconv.ParseFloat(f[0], 64)
	period, err2 := strconv.ParseFloat(f[1], 64)
	if err1 != nil || err2 != nil || quota <= 0 || period <= 0 {
		return 0
	}
	return quota / period
}

func read(root, name string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(root, name))
	return strings.TrimSpace(string(b)), err == nil
}

// Flags is goflags with -p first, so a later flag still wins, and ok false
// when goflags already sets -p or P is 0.
func (s Settings) Flags(goflags string) (string, bool) {
	if s.P <= 0 {
		return "", false
	}
	for _, f := range strings.Fields(goflags) {
		if strings.HasPrefix(f, "-p=") || strings.HasPrefix(f, "--p=") {
			return "", false
		}
	}
	return strings.TrimSpace("-p=" + strconv.Itoa(s.P) + " " + strings.TrimSpace(goflags)), true
}

// Env is what to add to environ, a command's environment, for its go
// commands. The GOFLAGS it builds on is what go env reports in dir, which
// counts the go env file, or environ's own when go can't say within ctx or
// 30 seconds.
func (s Settings) Env(ctx context.Context, environ []string, dir string) []string {
	var out []string
	get := func(k string) string {
		v := ""
		for _, kv := range environ {
			if val, ok := strings.CutPrefix(kv, k+"="); ok {
				v = val
			}
		}
		return v
	}
	if s.P > 0 {
		goflags := get("GOFLAGS")
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", "env", "GOFLAGS")
		cmd.Dir, cmd.Env = dir, slices.Concat(environ, []string{"GOTOOLCHAIN=local"})
		if b, err := cmd.Output(); err == nil {
			goflags = strings.TrimSpace(string(b))
		}
		if f, ok := s.Flags(goflags); ok {
			out = append(out, "GOFLAGS="+f)
		}
	}
	if s.Procs > 0 && get("GOMAXPROCS") == "" {
		out = append(out, "GOMAXPROCS="+strconv.Itoa(s.Procs))
	}
	return out
}

// Script is the launch script lines that do what Env does, in the shell.
// Like term.ScratchLine it comes after the env pipe, so it sees the
// environment the worker gets.
func (s Settings) Script() string {
	var b strings.Builder
	if s.P > 0 {
		fmt.Fprintf(&b, `g=$(GOTOOLCHAIN=local go env GOFLAGS 2>/dev/null) || g=$GOFLAGS
case " $g " in *" -p="*|*" --p="*) ;; *) export GOFLAGS="-p=%d${g:+ $g}" ;; esac
`, s.P)
	}
	if s.Procs > 0 {
		fmt.Fprintf(&b, "[ -n \"$GOMAXPROCS\" ] || export GOMAXPROCS=%d\n", s.Procs)
	}
	return b.String()
}
