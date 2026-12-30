package supervisor

import (
	"fmt"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func activePROwner(q store.Q, url string) (*store.Lane, error) {
	ls, err := store.ListLanes(q, "")
	if err != nil {
		return nil, err
	}
	for _, owner := range ls {
		switch lane.State(owner.State) {
		case lane.Closed, lane.Cancelled, lane.Failed:
			continue
		}
		if owner.PRURL == url && owner.Follow != devlane.FollowOff && owner.FollowEnd == "" &&
			(followed(&owner) || owner.FollowRound != "") {
			return &owner, nil
		}
	}
	return nil, nil
}

func basePRNotice(q store.Q, l *store.Lane) (string, error) {
	url := devlane.DecodeFollowSeen(l.FollowSeen).BasePRURL
	if url == "" {
		return "", nil
	}
	owner, err := activePROwner(q, url)
	if err != nil || owner != nil {
		return "", err
	}
	if merged, err := prMerged(q, url); err != nil || merged {
		return "", err
	}
	return fmt.Sprintf(". Base PR %s is not followed. Use adopt_pr with repo %s and that PR number to enroll it", url, l.Repo), nil
}

// prMerged reports whether a lane saw the PR at url merge, which leaves a
// stacked lane's base PR nothing to follow.
func prMerged(q store.Q, url string) (bool, error) {
	ls, err := store.ListLanes(q, "")
	if err != nil {
		return false, err
	}
	for _, l := range ls {
		if l.PRURL == url && l.FollowEnd == "merged" {
			return true, nil
		}
	}
	return false, nil
}
