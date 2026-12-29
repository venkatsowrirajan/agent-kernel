package skills

// What the kernel falls back on for a pack that doesn't say: the plugin
// names of a pack with no roles, and the start skills of a pack with no
// skill graph the kernel reads.

// Plugin is the legacy plugin that dev lanes load from a pack with no roles.
const Plugin = "factory-worker"

// ReviewerPlugin is the legacy plugin that report and review lanes load.
const ReviewerPlugin = "factory-reviewer"

// CaptainPlugin is the legacy captain plugin for a pack with no roles. The
// factory app's captain skill tool serves the captain role.
const CaptainPlugin = "factory-captain"

// legacyPlugins maps each role to its plugin in a pack with no roles.
var legacyPlugins = map[string]string{RoleDev: Plugin, RoleReview: ReviewerPlugin, RoleCaptain: CaptainPlugin}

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
