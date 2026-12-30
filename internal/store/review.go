package store

// ReviewModel is one reviewer in the ordered rotation.
type ReviewModel struct {
	Model   string `json:"model" jsonschema:"reviewer model ID, passed unchanged"`
	Harness string `json:"harness,omitempty" jsonschema:"optional reviewer harness; otherwise use the lane or repo reviewer harness"`
	Effort  string `json:"effort,omitempty" jsonschema:"optional reasoning effort supported by the harness"`
}

// ReviewCycle keeps settings and progress together across restarts. Since is
// the history offset when delivery or a lane retry last reset the review budget,
// never a worker bounce.
type ReviewCycle struct {
	Models       []ReviewModel `json:"models,omitempty"`
	Rounds       int           `json:"rounds,omitempty"`
	History      []ReviewRound `json:"history,omitempty"`
	Since        int           `json:"since,omitempty"`
	Extra        int           `json:"extra,omitempty"`
	Pending      bool          `json:"pending,omitempty"`
	QuestionHead string        `json:"question_head,omitempty"`
	// RefusedHead is set while the captain's question about a reviewer that
	// can't review Head is open.
	RefusedHead string    `json:"refused_head,omitempty"`
	Retry       bool      `json:"retry,omitempty"`
	Next        int       `json:"next,omitempty"`
	Started     int       `json:"started,omitempty"`
	Optional    []Finding `json:"optional,omitempty"`
}

type ReviewRound struct {
	Lane    string `json:"lane"`
	Model   string `json:"model"`
	Harness string `json:"harness"`
	Effort  string `json:"effort,omitempty"`
	// ModelSource is where Model came from (a Source* value), so a round
	// whose model is "" reads as the harness's default. '' on older rounds.
	ModelSource string    `json:"model_source,omitempty"`
	Head        string    `json:"head"`
	Verdict     string    `json:"verdict"`
	Blocking    int       `json:"blocking"`
	Findings    []Finding `json:"findings,omitempty"`
	Reason      string    `json:"reason,omitempty"`
}

// ChecksGate is the no-checks gate's state on a lane. Pending is set while
// the captain's question about delivering Head with no checks is open. With
// Base set, the question is instead about Head's checks, of CheckKey Key,
// failing only in Tests, which fail on the lane's base at Base too.
type ChecksGate struct {
	Pending bool     `json:"pending,omitempty"`
	Head    string   `json:"head,omitempty"`
	Base    string   `json:"base,omitempty"`
	Tests   []string `json:"tests,omitempty"`
	Key     string   `json:"key,omitempty"`
}

// SizeGate is the diff-size gate's state on a lane. Pending is set while the
// captain's question about Head, of Lines added lines in Files files, is
// open. Allowed is the added lines last let through over the limit, by the
// captain's deliver anyway or by the gate delivering a head with no seam
// named, or the PR's size when the lane adopted it over the limit. Without
// one the repo's limit applies, and with one a later head is asked about only
// when it grows past both the limit and 1.5 times Allowed.
type SizeGate struct {
	Pending bool   `json:"pending,omitempty"`
	Head    string `json:"head,omitempty"`
	Lines   int    `json:"lines,omitempty"`
	Files   int    `json:"files,omitempty"`
	Allowed int    `json:"allowed,omitempty"`
	// Seam is where the worker's last completion said its change splits
	// naturally, and Split the seam the gate last sent the lane back to
	// split at, which it doesn't send it back for twice.
	Seam  string `json:"seam,omitempty"`
	Split string `json:"split,omitempty"`
}
