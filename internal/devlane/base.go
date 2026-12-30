package devlane

import (
	"cmp"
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
//   - <remote>/<branch>, where <remote> is a remote of the repo other than
//     origin, is that remote's branch, such as a branch on your fork.
type BaseRef struct {
	Remote string // the remote to fetch from, or "" for origin
	Src    string // the ref on that remote
	Ref    string // the local ref that holds its tip
}

// pullHead matches a PR head ref as a base names it.
var pullHead = regexp.MustCompile(`^pull/[1-9][0-9]*/head$`)

// ResolveBase resolves base, a lane's base branch, in repo. A base with a
// slash reads git's remotes, so it can name one; any other runs nothing.
func ResolveBase(repo, base string) BaseRef {
	if pullHead.MatchString(base) {
		return BaseRef{Src: "refs/" + base, Ref: "refs/ak/base/" + base}
	}
	if remote, branch, ok := strings.Cut(base, "/"); ok && remote != "origin" {
		if out, err := git(repo, "remote"); err == nil && slices.Contains(strings.Fields(out), remote) {
			return BaseRef{Remote: remote, Src: "refs/heads/" + branch, Ref: "refs/ak/base/" + base}
		}
	}
	return BaseRef{Src: "refs/heads/" + base, Ref: "refs/remotes/origin/" + base}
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

// fetchArgs are git's arguments to fetch the base into its ref. origin is
// where origin's refs come from: the lane's recorded URL, or "origin".
func (b BaseRef) fetchArgs(origin string) []string {
	return []string{"fetch", cmp.Or(b.Remote, origin), "+" + b.Src + ":" + b.Ref}
}
