package devlane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
)

// A BaseRef says where a lane's base comes from and which local ref holds
// its tip. A plain branch is origin's and lives at origin/<base>, as it
// always has. Two other forms live in refs the kernel owns, under
// refs/ak/base/, so the kernel can fetch them without a change to the
// user's git config:
//
//   - pull/N/head is GitHub's ref for PR N's head on origin. GitHub moves it
//     when the PR's branch moves, even when that branch is on a fork.
//   - refs/remotes/<remote>/<branch>, where <remote> is a remote of the
//     repo other than origin, is that remote's branch, such as a branch on
//     your fork. PinBase writes a submit's <remote>/<branch> this way.
type BaseRef struct {
	Remote string // the remote to fetch from, or "" for origin
	Src    string // the ref on that remote
	Ref    string // the local ref that holds its tip
}

// pullHead matches a PR head ref as a base names it.
var pullHead = regexp.MustCompile(`^pull/[1-9][0-9]*/head$`)

// remotesPrefix starts a base pinned to a remote other than origin.
const remotesPrefix = "refs/remotes/"

// ResolveBase resolves base, a lane's base branch as PinBase stored it. It
// reads only the name, never the repo's remotes, so a remote added or
// removed after submit can't move a lane to another base.
func ResolveBase(base string) BaseRef {
	if pullHead.MatchString(base) {
		return BaseRef{Src: "refs/" + base, Ref: "refs/ak/base/" + base}
	}
	if rest, ok := strings.CutPrefix(base, remotesPrefix); ok {
		// A remote git would read as an option is never one.
		if remote, branch, ok := strings.Cut(rest, "/"); ok && remote != "origin" && branch != "" &&
			!strings.HasPrefix(remote, "-") {
			return BaseRef{Remote: remote, Src: "refs/heads/" + branch, Ref: "refs/ak/base/" + rest}
		}
	}
	return BaseRef{Src: "refs/heads/" + base, Ref: "refs/remotes/origin/" + base}
}

// PinBase turns base, as a submit gives it, into the name the lane keeps,
// which ResolveBase reads with no repo at hand. <remote>/<branch>, where
// <remote> is a remote of repo other than origin, becomes
// refs/remotes/<remote>/<branch>, unless origin has that branch now. It
// asks origin, at URL origin, rather than read a remote-tracking ref that
// may be stale: a branch on origin always wins, as it did before remotes
// counted. refs/remotes/origin/<branch> becomes <branch>. A
// refs/remotes/<remote>/<branch> base whose remote repo doesn't have is
// refused, and so is a base origin can't be asked about.
func PinBase(ctx context.Context, repo, origin, base string) (string, error) {
	remotes, err := remoteNames(repo)
	if err != nil {
		return "", err
	}
	if rest, ok := strings.CutPrefix(base, remotesPrefix); ok {
		remote, branch, _ := strings.Cut(rest, "/")
		switch {
		case remote == "origin" && branch != "":
			return branch, nil
		case branch == "" || !slices.Contains(remotes, remote):
			return "", fmt.Errorf("base %s names no remote of %s", base, repo)
		}
		return base, nil
	}
	if !namesRemote(base, remotes) {
		return base, nil
	}
	_, err = gitCtx(ctx, repo, "ls-remote", "--exit-code", origin, "refs/heads/"+base)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return base, nil
	case errors.As(err, &exit) && exit.ExitCode() == 2 && ctx.Err() == nil:
		// Exit 2 is "no such ref", which is only on the remote.
		return remotesPrefix + base, nil
	}
	return "", fmt.Errorf("can't ask origin whether it has branch %s, which also names remote %s's branch: %w",
		base, strings.SplitN(base, "/", 2)[0], err)
}

// PinAsksOrigin reports whether PinBase of base asks origin over the
// network, so a caller can run it off its hot path.
func PinAsksOrigin(repo, base string) bool {
	remotes, err := remoteNames(repo)
	return err == nil && !strings.HasPrefix(base, remotesPrefix) && namesRemote(base, remotes)
}

// namesRemote reports whether base's first segment is one of remotes, other
// than origin, so base could be that remote's branch.
func namesRemote(base string, remotes []string) bool {
	remote, _, ok := strings.Cut(base, "/")
	return ok && !pullHead.MatchString(base) && remote != "origin" && slices.Contains(remotes, remote)
}

func remoteNames(repo string) ([]string, error) {
	out, err := git(repo, "remote")
	return strings.Fields(out), err
}

// External reports whether the base is anything but a branch on origin. A
// PR can't target one, so a lane on it can't deliver by pr.
func (b BaseRef) External() bool { return strings.HasPrefix(b.Ref, "refs/ak/") }

// Name is how messages and briefs name the base: origin/<branch>, as git
// shortens it, or the full kernel ref, which git and a worker can both use.
func (b BaseRef) Name() string {
	if b.External() {
		return b.Ref
	}
	return strings.TrimPrefix(b.Ref, "refs/remotes/")
}

// fetchArgs are git's arguments to fetch the base into its ref, with flags
// before the remote. origin is where origin's refs come from: the lane's
// recorded URL, or "origin".
func (b BaseRef) fetchArgs(origin string, flags ...string) []string {
	return append(append([]string{"fetch"}, flags...), cmp.Or(b.Remote, origin), "+"+b.Src+":"+b.Ref)
}
