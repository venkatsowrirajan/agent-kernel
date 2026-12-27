package supervisor

import (
	"path/filepath"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/term"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// ghShim writes the gh shim for lane l's run into runDir when the lane's
// repo has an account, so the worker's own gh calls run as that account, and
// returns its dir. It returns "" when the repo has none, the kernel runs no
// accounts (devlane.UseAccounts), or there is no gh to run. A shim it
// can't write is a refusal.
func (sv *Supervisor) ghShim(l *store.Lane, runDir string) (string, error) {
	gh := devlane.AccountsGH()
	if gh == "" || l.Repo == "" {
		return "", nil
	}
	account, r, err := devlane.AccountAt(sv.S.DB, l.Repo)
	if err != nil || r == nil || account.Login == "" {
		return "", err
	}
	// Resolved here, never on a PATH the shim's dir is on.
	real, err := term.ResolveGH(gh)
	if err != nil {
		sv.logf("lane %s: no gh for the worker to run as %s: %v", l.ID, account, err)
		return "", nil
	}
	host := devlane.GHHost(r.Origin)
	dir := filepath.Join(runDir, "gh-shim")
	shim := term.GHShim{Real: real, Login: account.Login, Host: host, TokenVar: devlane.GHTokenVar(host)}
	if _, err := shim.Write(dir); err != nil {
		return "", reject("%v", err)
	}
	return dir, nil
}
