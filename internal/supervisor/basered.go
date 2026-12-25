package supervisor

import (
	"context"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
)

// AttnBaseRed is a followed PR's new failures that all fail on its base
// too, so the kernel started no fix round for them.
const AttnBaseRed = "pr_base_red"

// maxBaseRed bounds the base-check cache; past it the cache starts over.
const maxBaseRed = 256

// baseRead is the check runs that fail on a PR's base commit sha, by name.
type baseRead struct {
	sha string
	red map[string]bool
}

// check is where check name also fails, "<base> at <sha7>", or "" when it
// doesn't or b wasn't read.
func (b *baseRead) check(name, base string) string {
	if b == nil || !b.red[name] {
		return ""
	}
	return base + " at " + sha7(b.sha)
}

// run is check for workflow run r: it fails on the base when each of its
// failed jobs does. A run whose jobs the read can't tie to it doesn't.
func (b *baseRead) run(st *devlane.PRStatus, r devlane.CIRun, base string) string {
	if b == nil || r.SuiteID == 0 {
		return ""
	}
	job := ""
	for _, c := range st.Checks {
		if c.SuiteID != r.SuiteID || c.Result != devlane.CIFail {
			continue
		}
		if !b.red[c.Name] {
			return ""
		}
		job = c.Name
	}
	return b.check(job, base)
}

// readBase reads which checks fail on the base commit of fj's PR, once per
// base SHA, when the read shows new failures to compare. A failed read
// leaves fj.base nil, so the round starts as it would without it.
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
	red, ok := sv.baseRed[key]
	sv.baseMu.Unlock()
	if !ok {
		checks, err := bc.CheckRuns(ctx, dir, prURL, st.BaseSHA)
		if err != nil {
			fj.notes = append(fj.notes, fmt.Sprintf("reading the checks on base %s at %s, so the round starts "+
				"without them: %v", st.Base, short(st.BaseSHA), err))
			return
		}
		settled := true
		red = []string{}
		for _, c := range checks {
			switch c.Result {
			case devlane.CIFail:
				red = append(red, c.Name)
			case devlane.CIPending:
				settled = false
			}
		}
		// A pending check may fail yet, so only a settled base is kept.
		if settled {
			sv.baseMu.Lock()
			if sv.baseRed == nil || len(sv.baseRed) >= maxBaseRed {
				sv.baseRed = map[string][]string{}
			}
			sv.baseRed[key] = red
			sv.baseMu.Unlock()
		}
	}
	fj.base = &baseRead{sha: st.BaseSHA, red: map[string]bool{}}
	for _, n := range red {
		fj.base.red[n] = true
	}
}

// baseRedOnly reports whether there are failures and every one also fails
// on the base.
func baseRedOnly(fails []devlane.FollowFail) bool {
	return len(fails) > 0 && !slices.ContainsFunc(fails, func(x devlane.FollowFail) bool { return x.OnBase == "" })
}

// noteBaseRed is the note for fails, which all fail on base at sha too. The
// same SHA and check names keep the old note, so the captain hears once.
func noteBaseRed(old *devlane.BaseRed, fails []devlane.FollowFail, base, sha string) *devlane.BaseRed {
	var names []string
	for _, x := range fails {
		names = append(names, x.Name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	if old != nil && old.SHA == sha && slices.Equal(old.Checks, names) {
		return old
	}
	return &devlane.BaseRed{Base: base, SHA: sha, Checks: names}
}

// baseRedItem is the attention item for a following lane's base-red note.
// Its key names the base SHA and the check set, so it's pushed once.
func baseRedItem(v *LaneView) *AttentionItem {
	if v.State != string(lane.Following) {
		return nil
	}
	n := devlane.DecodeFollowSeen(v.FollowSeen).BaseRed
	if n == nil {
		return nil
	}
	h := fnv.New64a()
	h.Write([]byte(strings.Join(n.Checks, "\x00")))
	return &AttentionItem{Key: fmt.Sprintf("%s:%s:%s:%x", AttnBaseRed, v.ID, n.SHA, h.Sum64()), Kind: AttnBaseRed,
		Lane: v, Judge: &JudgeItem{Lead: fmt.Sprintf("checks failing on %s also fail on %s at %s, so the kernel "+
			"started no fix round for them", v.PRURL, n.Base, sha7(n.SHA)), Words: strings.Join(n.Checks, ", ")}}
}
