package devlane

import (
	"os"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.ScrubGit()
	os.Exit(m.Run())
}
