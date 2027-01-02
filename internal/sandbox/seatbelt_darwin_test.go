//go:build darwin

package sandbox

import (
	"context"
	"os/exec"
	"testing"
)

func TestProbeSeatbeltLive(t *testing.T) {
	if err := ProbeSeatbelt(context.Background(), ""); err != nil {
		t.Fatalf("ProbeSeatbelt live error = %v", err)
	}
}

func TestSeatbeltProfileAcceptedBySandboxExec(t *testing.T) {
	worktree := t.TempDir()
	runDir := t.TempDir()
	spec := Spec{
		Mode:         ModeWorkspaceWrite,
		Network:      NetProxyOnly,
		Worktree:     worktree,
		RunDir:       runDir,
		ScratchDir:   t.TempDir(),
		MaskedPaths:  []string{worktree + "/secret"},
		ProxyPorts:   []int{18080},
		ProxySockets: []string{runDir + "/proxy.sock"},
	}
	profPath, err := WriteSeatbeltProfile(spec)
	if err != nil {
		t.Fatalf("WriteSeatbeltProfile error = %v", err)
	}
	args, err := BuildSeatbeltArgs(profPath, []string{"/usr/bin/true"})
	if err != nil {
		t.Fatalf("BuildSeatbeltArgs error = %v", err)
	}
	cmd := exec.Command(defaultSeatbeltBin, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sandbox-exec rejected generated profile (%v): %s", err, out)
	}
}
