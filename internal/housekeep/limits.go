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
}

// Defaults are the limits when no variable sets them.
var Defaults = Limits{UnmergedDays: 7}

// MaxUnmergedDays is the longest grace UnmergedEnv may set: ten years.
const MaxUnmergedDays = 3650

// UnmergedEnv sets Limits.UnmergedDays.
const UnmergedEnv = "AK_UNMERGED_CLEANUP_DAYS"

// FromEnv is Defaults with each variable in getenv that is set put in. A
// value that isn't a positive whole number is an error, and its default
// stays.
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
	return l, nil
}

// WithDefaults is l with each zero field set to its default.
func (l Limits) WithDefaults() Limits {
	if l.UnmergedDays == 0 {
		l.UnmergedDays = Defaults.UnmergedDays
	}
	return l
}
