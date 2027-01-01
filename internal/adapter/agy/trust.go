package agy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/term"
)

// agy asks "Do you trust the contents of this project?" in a folder it has
// not seen, and an unanswered dialog sends the turn into agy's scratch
// directory instead of the worktree. It skips the dialog for a folder listed
// in trustedWorkspaces in its settings. On agy 1.6.0+, Prepare passes those
// paths through --settings for that session only; on older versions, Trust
// writes them into settings.json. Launch answers the dialog if it renders
// anyway.

// Profile is ~/.gemini/antigravity-cli, with settings.json the trust store.
// Where in ~/.gemini agy keeps its login is unverified, and no variable is
// known to move it.
func (a *Adapter) Profile(env []string) (adapter.Profile, error) {
	p := adapter.Profile{LoginVars: a.patterns()}
	home := adapter.Getenv(env, "HOME")
	if home == "" {
		return p, errors.New("HOME is not set")
	}
	dir := filepath.Join(home, ".gemini", "antigravity-cli")
	p.ConfigPaths, p.TrustStore = []string{dir}, filepath.Join(dir, "settings.json")
	return p, nil
}

// trustedWorkspaces returns the resolved and (when different) logical paths
// for worktree, which must be the top of a linked git worktree. agy compares
// the logical working directory, so both forms are listed.
func trustedWorkspaces(worktree string) ([]string, error) {
	real, err := term.LinkedWorktree(worktree)
	if err != nil {
		return nil, err
	}
	logical, err := filepath.Abs(worktree)
	if err != nil {
		return nil, err
	}
	want := []string{real}
	if logical != real {
		want = append(want, logical)
	}
	return want, nil
}

// sessionTrustSettings builds the session-only --settings JSON that trusts
// worktree for agy 1.6.0+ without mutating the user's settings.json.
func sessionTrustSettings(worktree string) (string, error) {
	want, err := trustedWorkspaces(worktree)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(struct {
		TrustedWorkspaces []string `json:"trustedWorkspaces"`
	}{TrustedWorkspaces: want})
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Trust adds worktree, which must be the top of a linked git worktree, to
// trustedWorkspaces in store, a Profile's TrustStore. agy compares the
// logical working directory, so both the path as given and its resolved form
// are listed. Other keys and entries are kept as they are.
func Trust(store, worktree string) error {
	want, err := trustedWorkspaces(worktree)
	if err != nil {
		return err
	}
	real := want[0]
	if err := os.MkdirAll(filepath.Dir(store), 0o700); err != nil {
		return err
	}
	err = term.EditStore(store, func(orig []byte) ([]byte, error) {
		root, err := term.DecodeObject(orig)
		if err != nil {
			return nil, err
		}
		var list []json.RawMessage
		if raw, ok := root.Get("trustedWorkspaces"); ok {
			if err := json.Unmarshal(raw, &list); err != nil || list == nil {
				return nil, errors.New("trustedWorkspaces is not a list")
			}
		}
		have := listed(list)
		for _, p := range want {
			if !slices.Contains(have, p) {
				b, _ := json.Marshal(p)
				list = append(list, b)
			}
		}
		raw, err := json.Marshal(list)
		if err != nil {
			return nil, err
		}
		return term.Indent(root.Set("trustedWorkspaces", raw), orig)
	}, func(store string) bool { return trusted(store, want...) })
	if err != nil {
		return fmt.Errorf("trust for %s not recorded: %w", real, err)
	}
	return nil
}

// listed returns the string entries of a trustedWorkspaces list.
func listed(list []json.RawMessage) []string {
	var out []string
	for _, raw := range list {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			out = append(out, s)
		}
	}
	return out
}

func trusted(store string, paths ...string) bool {
	data, err := os.ReadFile(store)
	if err != nil {
		return false
	}
	var v struct {
		TrustedWorkspaces []json.RawMessage `json:"trustedWorkspaces"`
	}
	if json.Unmarshal(data, &v) != nil {
		return false
	}
	have := listed(v.TrustedWorkspaces)
	for _, p := range paths {
		if !slices.Contains(have, p) {
			return false
		}
	}
	return true
}
