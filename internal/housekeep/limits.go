// Package housekeep keeps what the kernel makes for itself from piling up,
// starting with each worker run's tmp dir. It deletes only the kernel's own
// files: a lane's branch and worktree go through the lane's cleanup and its
// guards, never through here.
package housekeep

import (
	"fmt"
	"os"
	"strconv"
)

// Limits are the housekeeping thresholds, each from an environment
// variable read where the supervisor starts.
type Limits struct {
	// UnmergedDays is how long a lane whose followed PR closed without
	// merging keeps its worktree before the kernel cleans it up through the
	// usual guards.
	UnmergedDays int
	// EventRetentionDays is how long the kernel keeps the done hook events
	// of exited runs, the fired or cancelled timers of exited runs or closed
	// lanes, and the finished outbox notes, before it deletes them.
	EventRetentionDays int
	// KeepEvents turns that delete off, so EventRetentionDays is unused.
	KeepEvents bool
}

// Defaults are the limits when no variable sets them.
var Defaults = Limits{UnmergedDays: 7, EventRetentionDays: 3}

// MaxUnmergedDays is the longest grace UnmergedEnv may set, and the
// longest window EventRetentionEnv may set: ten years.
const MaxUnmergedDays = 3650

// UnmergedEnv sets Limits.UnmergedDays.
const UnmergedEnv = "AK_UNMERGED_CLEANUP_DAYS"

// EventRetentionEnv sets Limits.EventRetentionDays. 0 sets
// Limits.KeepEvents instead.
const EventRetentionEnv = "AK_EVENT_RETENTION_DAYS"

// FromEnv is Defaults with each variable in getenv that is set put in. A
// value that isn't a whole number in range is an error, and its default
// stays. UnmergedEnv must be positive, and EventRetentionEnv may be 0.
func FromEnv(getenv func(string) string) (Limits, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	l := Defaults
	if v := getenv(UnmergedEnv); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > MaxUnmergedDays {
			return l, fmt.Errorf("%s: want a whole number of days from 1 to %d, got %q", UnmergedEnv, MaxUnmergedDays, v)
		}
		l.UnmergedDays = n
	}
	if v := getenv(EventRetentionEnv); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > MaxUnmergedDays {
			return l, fmt.Errorf("%s: want a whole number of days from 0 to %d, got %q", EventRetentionEnv, MaxUnmergedDays, v)
		}
		l.EventRetentionDays, l.KeepEvents = n, n == 0
	}
	return l, nil
}

// WithDefaults is l with each zero field set to its default.
func (l Limits) WithDefaults() Limits {
	if l.UnmergedDays == 0 {
		l.UnmergedDays = Defaults.UnmergedDays
	}
	if l.EventRetentionDays == 0 {
		l.EventRetentionDays = Defaults.EventRetentionDays
	}
	return l
}
