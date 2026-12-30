package skills

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// GraphVersion is the version of the pack's skill graph the kernel reads.
// A registry with another graph.version keeps the kernel's built-in
// behaviour: its own review cap and Starts.
const GraphVersion = 1

// LaneState is the lane state a move's when names. "" matches every move.
type LaneState string

const (
	Delivered   LaneState = "delivered"   // the lane's change is on a PR
	Undelivered LaneState = "undelivered" // the lane hasn't delivered yet
)

// GraphMax is the largest graph version or loop limit a registry may
// write. A larger one is malformed, so the published schema and the
// kernel refuse the same numbers.
const GraphMax = 1000

// GuardUser marks a move that needs the user's yes. Such a move is never a
// default.
const GuardUser = "user"

// OnLimitAskUser is what a loop does at its cap: ask the user.
const OnLimitAskUser = "ask_user"

// OnLimitValues lists the on_limit values the kernel takes. The kernel owns
// what each does, so a pack can only pick from them: a pin with any other
// value is refused.
var OnLimitValues = []string{OnLimitAskUser}

// OutcomeDone is a move's outcome when it names none. OutcomeChanges is a
// review's request_changes.
const (
	OutcomeDone    = "done"
	OutcomeChanges = "changes"
)

// Terminals a move can go to instead of a skill.
const (
	MoveEnd  = "end"
	MoveUser = "user"
)

// Move is one move out of a skill in the pack's graph. To is a skill, or a
// terminal: end or user.
type Move struct {
	To      string    `json:"to"`
	On      string    `json:"on,omitempty"`
	When    LaneState `json:"when,omitempty"`
	Guard   string    `json:"guard,omitempty"`
	Default bool      `json:"default,omitempty"`
	// Loop marks a move that repeats and counts against the cap: Limit
	// when set, else the graph's.
	Loop    bool   `json:"loop,omitempty"`
	Limit   int    `json:"limit,omitempty"`
	OnLimit string `json:"on_limit,omitempty"`
}

// Graph is the skill graph in a pack's registry.json: the moves out of each
// skill, keyed by the outcome the skill ends with, and the loop cap.
type Graph struct {
	Version int
	limit   int
	onLimit string
	next    map[string][]Move
	// entry lists the skills each entry trigger starts, in the
	// registry's order.
	entry map[string][]string
}

// Entry is a skill's entry in the graph: the triggers that start it.
type Entry struct {
	On []string `json:"on"`
}

// ReadGraph reads the graph in the registry.json of the clone at dir. ok is
// false, with no error, for a registry with no graph or a graph.version the
// kernel doesn't know; for the latter g.Version names it. A graph of a known
// version with a bad shape is an error, so pinning refuses it.
func ReadGraph(dir string) (g Graph, ok bool, err error) {
	reg, _, err := readRegistry(dir)
	if err != nil || reg.Graph == nil || string(reg.Graph) == "null" {
		return Graph{}, false, err
	}
	// Read the version alone first: a later version may change the rest.
	var version struct {
		Version int `json:"version"`
	}
	if err := strictDecode(reg.Graph, &version); err != nil {
		return Graph{}, false, fmt.Errorf("registry.json graph: %w", err)
	}
	switch {
	case version.Version < 1:
		return Graph{}, false, fmt.Errorf("registry.json graph: version must be a positive integer")
	case version.Version > GraphMax:
		return Graph{}, false, fmt.Errorf("registry.json graph: version must be at most %d", GraphMax)
	case version.Version != GraphVersion:
		return Graph{Version: version.Version}, false, nil
	}
	var head struct {
		Limit   int    `json:"limit"`
		OnLimit string `json:"on_limit"`
	}
	if err := strictDecode(reg.Graph, &head); err != nil {
		return Graph{}, false, fmt.Errorf("registry.json graph: %w", err)
	}
	if err := checkLimit(head.Limit); err != nil {
		return Graph{}, false, fmt.Errorf("registry.json graph: %w", err)
	}
	if err := checkOnLimit(head.OnLimit); err != nil {
		return Graph{}, false, fmt.Errorf("registry.json graph: %w", err)
	}
	g = Graph{Version: version.Version, limit: head.Limit, onLimit: head.OnLimit, next: map[string][]Move{},
		entry: map[string][]string{}}
	for _, s := range reg.Skills {
		if s.Entry != nil {
			var e *Entry
			if err := strictDecode(s.Entry, &e); err != nil {
				return Graph{}, false, fmt.Errorf("registry.json skill %s entry: %w", s.Name, err)
			}
			if e != nil {
				for _, on := range e.On {
					if !slices.Contains(g.entry[on], s.Name) {
						g.entry[on] = append(g.entry[on], s.Name)
					}
				}
			}
		}
		if s.Next == nil {
			continue
		}
		var moves []Move
		if err := strictDecode(s.Next, &moves); err != nil {
			return Graph{}, false, fmt.Errorf("registry.json skill %s next: %w", s.Name, err)
		}
		for i := range moves {
			if err := checkMove(&moves[i]); err != nil {
				return Graph{}, false, fmt.Errorf("registry.json skill %s next[%d]: %w", s.Name, i, err)
			}
		}
		g.next[s.Name] = moves
	}
	return g, true, nil
}

// checkMove checks m's shape and fills in its outcome.
func checkMove(m *Move) error {
	switch {
	case m.To == "":
		return fmt.Errorf("a move needs to")
	case m.When != "" && m.When != Delivered && m.When != Undelivered:
		return fmt.Errorf("when %q isn't %s or %s", m.When, Delivered, Undelivered)
	case m.Guard != "" && m.Guard != GuardUser:
		return fmt.Errorf("guard %q isn't %s", m.Guard, GuardUser)
	case m.Guard != "" && m.Default:
		return fmt.Errorf("a guarded move can't be a default")
	}
	if err := checkLimit(m.Limit); err != nil {
		return err
	}
	if m.On == "" {
		m.On = OutcomeDone
	}
	return checkOnLimit(m.OnLimit)
}

func checkLimit(n int) error {
	switch {
	case n < 0:
		return fmt.Errorf("limit must not be negative")
	case n > GraphMax:
		return fmt.Errorf("limit must be at most %d", GraphMax)
	}
	return nil
}

// strictDecode decodes raw into v and checks its keys with exactKeys.
func strictDecode[T any](raw []byte, v *T) error {
	if err := json.Unmarshal(raw, v); err != nil {
		return err
	}
	return exactKeys(raw, reflect.TypeFor[T]())
}

func checkOnLimit(s string) error {
	if s != "" && !slices.Contains(OnLimitValues, s) {
		return fmt.Errorf("on_limit %q isn't one of: %s", s, strings.Join(OnLimitValues, ", "))
	}
	return nil
}

// Next lists the moves out of skill when it ends with outcome, on a lane in
// state st, defaults first and the rest in the registry's order. st ""
// lists the moves for every lane state.
func (g Graph) Next(skill, outcome string, st LaneState) []Move {
	var out []Move
	for _, m := range g.next[skill] {
		if m.On == outcome && (st == "" || m.When == "" || m.When == st) {
			out = append(out, m)
		}
	}
	slices.SortStableFunc(out, func(a, b Move) int {
		switch {
		case a.Default == b.Default:
			return 0
		case a.Default:
			return -1
		}
		return 1
	})
	return out
}

// Entered lists the skills trigger starts, in the registry's order.
func (g Graph) Entered(trigger string) []string { return slices.Clone(g.entry[trigger]) }

// Cap is the graph's loop cap and what a loop does at it. ok is false when
// the graph sets no cap.
func (g Graph) Cap() (limit int, onLimit string, ok bool) {
	if g.limit == 0 {
		return 0, "", false
	}
	if g.onLimit == "" {
		return g.limit, OnLimitAskUser, true
	}
	return g.limit, g.onLimit, true
}

// LoopCap is the cap on the loop move skill takes when it ends with outcome
// on a lane in state st, and what the loop does at it: the move's own limit
// and on_limit when it sets them, else the graph's. With no loop move there,
// it's the graph's cap. ok is false when neither sets a limit.
func (g Graph) LoopCap(skill, outcome string, st LaneState) (limit int, onLimit string, ok bool) {
	limit, onLimit, ok = g.Cap()
	for _, m := range g.Next(skill, outcome, st) {
		if !m.Loop {
			continue
		}
		if m.Limit > 0 {
			limit, ok = m.Limit, true
		}
		if m.OnLimit != "" {
			onLimit = m.OnLimit
		}
		break
	}
	if ok && onLimit == "" {
		onLimit = OnLimitAskUser
	}
	return limit, onLimit, ok
}
