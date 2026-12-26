package claude

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/term"
)

// Claude Code shows an interactive trust dialog for a directory it has not
// seen, and --dangerously-skip-permissions does not skip it in interactive
// mode. The dialog defaults to "exit", so a kernel cannot answer it; trust
// must be on record before launch.
//
// Trust registers only the worktree's own entry (Claude Code's trust check
// walks up from the working directory to it) and never sets the external
// CLAUDE.md import approval, which stays the user's decision.
//
// Every live Claude Code rewrites the shared store from its own copy, so one
// can save over a new entry after record confirmed it and before the new
// worker reads it. The dialog then shows anyway. TrustDialog and Retrust let
// the kernel record trust again for the exact worktree Prepare trusted for
// that run, so a relaunch finds it. The kernel never answers the dialog, and
// a judge's work dir is not retrusted.

// ConfigEnv moves Claude Code's config dir and .claude.json.
const ConfigEnv = "CLAUDE_CONFIG_DIR"

// Profile is ~/.claude and ~/.claude.json, or $CLAUDE_CONFIG_DIR, which
// holds both, with .claude.json the trust store.
func (a *Adapter) Profile(env []string) (adapter.Profile, error) {
	p := adapter.Profile{ConfigEnv: ConfigEnv, LoginVars: a.patterns()}
	if dir := adapter.Getenv(env, ConfigEnv); dir != "" {
		if !filepath.IsAbs(dir) {
			return p, fmt.Errorf("%s %q is relative, so the store Claude Code reads is ambiguous", ConfigEnv, dir)
		}
		p.ConfigPaths, p.TrustStore = []string{dir}, filepath.Join(dir, ".claude.json")
		return p, nil
	}
	home := adapter.Getenv(env, "HOME")
	if home == "" {
		return p, fmt.Errorf("neither %s nor HOME is set", ConfigEnv)
	}
	p.TrustStore = filepath.Join(home, ".claude.json")
	p.ConfigPaths = []string{filepath.Join(home, ".claude"), p.TrustStore}
	return p, nil
}

// Trust records hasTrustDialogAccepted for worktree in store, a Profile's
// TrustStore. worktree must be the top of a linked git worktree. Anything
// else (a primary checkout, a subdirectory, a plain directory) is refused, so
// the kernel only ever trusts the directories it created.
func Trust(store, worktree string) error {
	_, err := trust(store, worktree)
	return err
}

// trust is Trust, returning the key it recorded.
func trust(store, worktree string) (string, error) {
	key, err := term.LinkedWorktree(worktree)
	if err != nil {
		return "", err
	}
	return key, record(store, key)
}

// TrustRun records trust for a run that holds no worktree, a judge's: its
// cwd must be the work dir the kernel made in its run dir under AK_HOME/runs.
func TrustRun(store string, s adapter.LaunchSpec) error {
	key, err := term.RunWorkDir(s.AKHome, s.RunDir, s.Worktree)
	if err != nil {
		return err
	}
	return record(store, key)
}

// Lines of the trust dialog for a linked worktree, as 2.1.358 draws it.
// "No, exit" is preselected. A directory outside git gets "Trust this
// folder?" with no "Opened from" line, and that is not recognised.
const (
	trustTitle = "Trust this repository?"
	trustYes   = "Yes, I trust this repository"
	openedFrom = "Opened from "
)

// prepared is the trust a run's Prepare recorded: the store, the resolved
// key, the directory as the launch named it, and when.
type prepared struct {
	store, key, dir string
	at              time.Time
}

// preparedFor bounds how long a run's entry stays in trusts when nothing
// ends it through Exit. The dialog only matters until launch grace.
const preparedFor = time.Hour

func (a *Adapter) setPrepared(session string, p *prepared) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p == nil {
		delete(a.trusts, session)
		return
	}
	if a.trusts == nil {
		a.trusts = map[string]prepared{}
	}
	for name, old := range a.trusts {
		if p.at.Sub(old.at) > preparedFor {
			delete(a.trusts, name)
		}
	}
	a.trusts[session] = *p
}

// TrustDialog reads a screen for a trust dialog. shown reports anything that
// looks like one. dir is the directory of a dialog it recognises exactly:
// the title and the Yes option on lines of their own, and one line that
// starts "Opened from ". Any other trust dialog names "".
//
// A pane narrower than the "Opened from" line wraps the path onto the next
// line, so the dialog names a cut path and is refused. That fails safe:
// launch grace ends the run as it did before.
func (a *Adapter) TrustDialog(screen string) (dir string, shown bool) {
	title, yes, n := false, false, 0
	for _, line := range strings.Split(screen, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "❯"))
		switch {
		case line == trustTitle:
			title = true
		case line == trustYes:
			yes = true
		case strings.HasPrefix(line, openedFrom):
			dir, n = strings.TrimPrefix(line, openedFrom), n+1
		}
		if strings.HasPrefix(line, "Yes, I trust this") || strings.HasPrefix(line, "Trust ") && strings.HasSuffix(line, "?") {
			shown = true
		}
	}
	if !title || !yes || n != 1 {
		return "", shown
	}
	return dir, true
}

// Retrust records trust for h's worktree again, verified through EditStore.
// dir must be exactly the worktree Prepare trusted for the run, as launched
// or resolved, so the kernel never records one it did not create. A run this
// process did not prepare is refused. It presses nothing: "Yes" on a linked
// worktree's dialog records the primary checkout, which would trust every
// worktree of the repo.
func (a *Adapter) Retrust(h adapter.Handle, dir string) error {
	a.mu.Lock()
	p, ok := a.trusts[h.SessionName]
	a.mu.Unlock()
	if !ok {
		return fmt.Errorf("session %s was not prepared by this process, so its trusted worktree is unknown", h.SessionName)
	}
	if dir == "" || (dir != p.key && dir != p.dir) {
		return fmt.Errorf("the dialog names %q, not the run's own %s", dir, p.key)
	}
	return record(p.store, p.key)
}

func record(store, key string) error {
	// Claude Code may rewrite the store at any moment; EditStore writes only
	// over what it read and confirms the flag survived.
	err := term.EditStore(store, func(orig []byte) ([]byte, error) {
		root, err := term.DecodeObject(orig)
		if err != nil {
			return nil, err
		}
		projects := term.Object{}
		if raw, ok := root.Get("projects"); ok {
			if projects, err = term.DecodeObject(raw); err != nil {
				return nil, fmt.Errorf("projects: %w", err)
			}
		}
		entry := term.Object{}
		if raw, ok := projects.Get(key); ok {
			if e, err := term.DecodeObject(raw); err == nil {
				entry = e
			}
		}
		entry = entry.Set("hasTrustDialogAccepted", json.RawMessage("true"))
		projects = projects.Set(key, entry.Encode())
		return term.Indent(root.Set("projects", projects.Encode()), orig)
	}, func(store string) bool { return trusted(store, key) })
	if err != nil {
		return fmt.Errorf("trust for %s not recorded: %w", key, err)
	}
	return nil
}

func trusted(store, key string) bool {
	data, err := os.ReadFile(store)
	if err != nil {
		return false
	}
	var v struct {
		Projects map[string]struct {
			HasTrustDialogAccepted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	return json.Unmarshal(data, &v) == nil && v.Projects[key].HasTrustDialogAccepted
}
