package supervisor

import (
	"context"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// AttnBaseRed is a followed PR's new failures that all fail on its base
// too, so the kernel started no fix round for them.
const AttnBaseRed = "pr_base_red"

// maxBaseGreen bounds the cache of bases with nothing red; past it the cache
// starts over.
const maxBaseGreen = 256

// baseKey names a check run the same way on the base and the head: its app,
// its name and, for an Actions job, its workflow's name.
type baseKey struct {
	app      int64
	workflow string
	name     string
}

// baseRead is what the check runs on a PR's base commit sha say. red holds
// the keys whose every run there failed. A key that also passed, or is still
// running, isn't red.
type baseRead struct {
	sha string
	red map[baseKey]bool
}

// newBaseRead reads checks and runs, both on the base commit sha. An Actions
// job whose suite no run names has no workflow to match, so it's left out.
// settled is false while a check or run there hasn't finished.
func newBaseRead(sha string, checks []devlane.CICheck, runs []devlane.CIRun) (b *baseRead, settled bool) {
	settled = true
	workflow := map[int64]string{}
	for _, r := range runs {
		if r.SuiteID != 0 {
			workflow[r.SuiteID] = r.Name
		}
		settled = settled && r.Result != devlane.CIPending
	}
	all := map[baseKey]bool{}
	for _, c := range checks {
		settled = settled && c.Result != devlane.CIPending
		k := baseKey{app: c.AppID, name: c.Name}
		if c.App == devlane.ActionsApp {
			wf, ok := workflow[c.SuiteID]
			if !ok {
				continue
			}
			k.workflow = wf
		}
		failed := c.Result == devlane.CIFail
		if prev, ok := all[k]; ok {
			failed = failed && prev
		}
		all[k] = failed
	}
	b = &baseRead{sha: sha, red: map[baseKey]bool{}}
	for k, failed := range all {
		if failed {
			b.red[k] = true
		}
	}
	return b, settled
}

// at is where a base-red check also fails, "<base> at <sha7>".
func (b *baseRead) at(base string) string { return base + " at " + sha7(b.sha) }

// check is where check name, which isn't an Actions job, also fails on the
// base, or "" when it doesn't or b wasn't read. A commit status of that name
// is never compared, so it's never tagged.
func (b *baseRead) check(st *devlane.PRStatus, name, base string) string {
	if b == nil {
		return ""
	}
	n := 0
	for _, c := range st.Checks {
		if c.Name != name || c.Result != devlane.CIFail || c.App == devlane.ActionsApp {
			continue
		}
		if c.App == "" || !b.red[baseKey{app: c.AppID, name: c.Name}] {
			return ""
		}
		n++
	}
	if n == 0 {
		return ""
	}
	return b.at(base)
}

// run is check for workflow run r: it fails on the base when each of its
// failed jobs does, in a workflow of the same name. A run whose jobs the
// read can't tie to it doesn't.
func (b *baseRead) run(st *devlane.PRStatus, r devlane.CIRun, base string) string {
	if b == nil || r.SuiteID == 0 {
		return ""
	}
	n := 0
	for _, c := range st.Checks {
		if c.SuiteID != r.SuiteID || c.Result != devlane.CIFail {
			continue
		}
		if !b.red[baseKey{app: c.AppID, workflow: r.Name, name: c.Name}] {
			return ""
		}
		n++
	}
	if n == 0 {
		return ""
	}
	return b.at(base)
}

// readBase reads the checks on the base commit the PR names, when the read
// shows new failures to compare. That's the commit the PR's CI merged
// against. A base with checks that all finished and none red is cached by
// SHA. A red one is read again each time, since a rerun can turn it green. A
// failed read leaves fj.base nil, so the round starts as it would without
// it.
func (sv *Supervisor) readBase(ctx context.Context, w devlane.PRWatcher, dir, prURL string, st *devlane.PRStatus,
	fj *followJob) {
	bc, ok := w.(devlane.BaseChecker)
	if !ok || st.State != "OPEN" || fj.lane.State != string(lane.Following) ||
		len(newFails(st, &fj.lane, fj.head, fj.seen, nil)) == 0 {
		return
	}
	if st.BaseSHA == "" {
		fj.notes = append(fj.notes, "comparing failures with the base: the PR read has no base SHA")
		return
	}
	host, repo, _, _ := devlane.ParsePRURL(prURL)
	key := host + "/" + repo + "@" + st.BaseSHA
	sv.baseMu.Lock()
	green := sv.baseGreen[key]
	sv.baseMu.Unlock()
	if green {
		fj.base = &baseRead{sha: st.BaseSHA, red: map[baseKey]bool{}}
		return
	}
	checks, runs, err := bc.CommitChecks(ctx, dir, prURL, st.BaseSHA)
	if err != nil {
		fj.notes = append(fj.notes, fmt.Sprintf("reading the checks on base %s at %s, so the round starts "+
			"without them: %v", st.Base, short(st.BaseSHA), err))
		return
	}
	b, settled := newBaseRead(st.BaseSHA, checks, runs)
	fj.base = b
	// An empty read may only mean the base's checks haven't started.
	if settled && len(checks) > 0 && len(b.red) == 0 {
		sv.baseMu.Lock()
		if sv.baseGreen == nil || len(sv.baseGreen) >= maxBaseGreen {
			sv.baseGreen = map[string]bool{}
		}
		sv.baseGreen[key] = true
		sv.baseMu.Unlock()
	}
}

// baseRedOnly reports whether there are failures and every one also fails
// on the base.
func baseRedOnly(fails []devlane.FollowFail) bool {
	return len(fails) > 0 && !slices.ContainsFunc(fails, func(x devlane.FollowFail) bool { return x.OnBase == "" })
}

// noteBaseRed adds fails, which all fail on base at sha too, to old, the
// note for head kept so far. Its ID names the base SHA and the check names,
// so the same set on the same base is pushed to the captain once.
func noteBaseRed(old *devlane.BaseRed, fails []devlane.FollowFail, base, sha, head string) *devlane.BaseRed {
	n := &devlane.BaseRed{Base: base, SHA: sha, Head: head}
	if old != nil && old.SHA == sha && old.Head == head {
		n.Checks = slices.Clone(old.Checks)
	}
	for _, x := range fails {
		n.Checks = append(n.Checks, devlane.BaseRedCheck{Key: x.Key, Name: x.Name})
	}
	h := fnv.New64a()
	h.Write([]byte(sha + "\x00" + strings.Join(baseRedNames(n), "\x00")))
	n.ID = fmt.Sprintf("%s:%x", sha7(sha), h.Sum64())
	return n
}

// keepBaseRed prunes seen's base-red note after a read of st at the
// delivered head: it's dropped once the head moved on, and a check leaves it
// once it no longer fails or runs again. Such a check is marked unseen too,
// so if it fails again it's compared with the base again.
func keepBaseRed(seen *devlane.FollowSeen, st *devlane.PRStatus, head string) {
	n := seen.BaseRed
	if n == nil || n.Head != head {
		seen.BaseRed = nil
		return
	}
	var gone []string
	k := *n
	k.Checks = slices.DeleteFunc(slices.Clone(n.Checks), func(c devlane.BaseRedCheck) bool {
		if stillRed(st, head, c.Key) {
			return false
		}
		gone = append(gone, c.Key)
		return true
	})
	seen.Fails = slices.DeleteFunc(seen.Fails, func(key string) bool { return slices.Contains(gone, key) })
	seen.BaseRed = &k
	if len(k.Checks) == 0 {
		seen.BaseRed = nil
	}
}

// stillRed reports whether the failure key, as newFails names it on head,
// still fails on st or is running again: a workflow run by its id, at any
// attempt, or a check by its name.
func stillRed(st *devlane.PRStatus, head, key string) bool {
	red := func(result string) bool { return result == devlane.CIFail || result == devlane.CIPending }
	if name, ok := strings.CutPrefix(key, head+":check:"); ok {
		return slices.ContainsFunc(st.Checks, func(c devlane.CICheck) bool {
			return c.Name == name && c.App != devlane.ActionsApp && red(c.Result)
		})
	}
	var id int64
	var attempt int
	if _, err := fmt.Sscanf(strings.TrimPrefix(key, head+":run:"), "%d:%d", &id, &attempt); err != nil {
		return false
	}
	return slices.ContainsFunc(st.Runs, func(r devlane.CIRun) bool { return r.ID == id && red(r.Result) })
}

func baseRedNames(n *devlane.BaseRed) []string {
	var names []string
	for _, c := range n.Checks {
		names = append(names, c.Name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// baseRedItem is the attention item for a following lane's base-red note,
// while the note is for the delivered head.
func baseRedItem(q store.Q, v *LaneView) (*AttentionItem, error) {
	if v.State != string(lane.Following) {
		return nil, nil
	}
	n := devlane.DecodeFollowSeen(v.FollowSeen).BaseRed
	if n == nil {
		return nil, nil
	}
	head, err := DeliveredHead(q, v.ID)
	if err != nil || head != n.Head {
		return nil, err
	}
	return &AttentionItem{Key: fmt.Sprintf("%s:%s:%s", AttnBaseRed, v.ID, n.ID), Kind: AttnBaseRed, Lane: v,
		Judge: &JudgeItem{Lead: fmt.Sprintf("checks failing on %s also fail on %s at %s, so the kernel "+
			"started no fix round for them", v.PRURL, n.Base, sha7(n.SHA)),
			Words: strings.Join(baseRedNames(n), ", ")}}, nil
}
