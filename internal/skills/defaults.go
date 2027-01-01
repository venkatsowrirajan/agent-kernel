package skills

// What the kernel falls back on for a pack that doesn't say: the start
// skills of a pack with no skill graph the kernel reads.

// ReviewerPlugin is the plugin that holds the default pack's review skills.
// Refusals name it for the review a lane needs.
const ReviewerPlugin = "factory-reviewer"

// Starts maps each start context to the skill a run in it starts with, for
// a pack with no skill graph, or a graph version the kernel doesn't read.
// A pack with a graph names its start skills by trigger instead
// (PackStarts). Lanes record their map at their first launch with a pack,
// so a change here reaches only new lanes.
var Starts = map[string]string{
	StartDev:      "implement",
	StartFollow:   "pr-fix",
	StartReview:   "review",
	StartPRReport: "review-pr",
}
