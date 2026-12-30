// Package muse is the Meta Muse adapter, experimental until a native
// muse-cli exists. muse-cli speaks the Claude Code
// CLI surface (--version, auth status, prompt as last arg, hooks through
// ak hook claude), so it reuses the claude adapter with bridge caps: no
// trust store, skills pack, model or effort selection, and no resume.
// The model work itself is bridged to a Muse agent; see demo/muse-cli.
package muse

import (
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/claude"
	"github.com/venkatsowrirajan/agent-kernel/internal/session"
)

// Name is how a lane picks this adapter.
const Name = "muse"

// VerifiedVersions are the muse-cli versions this adapter was run against.
// Others need AK_ALLOW_UNVERIFIED=1.
var VerifiedVersions = []string{"0.1.0"}

// New returns the muse adapter launching bin (default muse-cli).
func New(backend session.Backend, others []session.Backend, bin string, pass []string) *claude.Adapter {
	if bin == "" {
		bin = "muse-cli"
	}
	return &claude.Adapter{Backend: backend, Others: others, Bin: bin, Pass: pass,
		HarnessName: Name, Versions: VerifiedVersions, Bridge: true}
}
