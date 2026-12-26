package captain

import (
	"os"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.ScrubGit()
	testenv.ScrubAK()
	os.Exit(testenv.WithCache(m.Run))
}
