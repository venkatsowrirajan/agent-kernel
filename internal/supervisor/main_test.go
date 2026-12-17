package supervisor

import (
	"fmt"
	"os"
	"testing"

	"github.com/venkata91/agent-kernel/internal/hcfake"
	"github.com/venkata91/agent-kernel/internal/testenv"
)

// The test binary doubles as a fake hc when AK_FAKE_HC_DIR is set; see
// package hcfake.
func TestMain(m *testing.M) {
	if dir := os.Getenv("AK_FAKE_HC_DIR"); dir != "" {
		os.Exit(hcfake.Main(dir, os.Args[1:]))
	}
	testenv.ScrubGit()
	testenv.ScrubAK("AK_KNOWN_BUGS")
	// Shared fixture defaults must be set before parallel tests start.
	for key, value := range map[string]string{
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME":     "ak test",
		"GIT_COMMITTER_NAME":  "ak test",
		"GIT_AUTHOR_EMAIL":    "ak@example.invalid",
		"GIT_COMMITTER_EMAIL": "ak@example.invalid",
	} {
		if err := os.Setenv(key, value); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	os.Exit(testenv.WithTmux(m))
}
