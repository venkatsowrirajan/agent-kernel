package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// TestGHShimAccount: a run gets a gh shim, as its repo's account, only when
// the repo has one.
func TestGHShimAccount(t *testing.T) {
	e := newEnv(t, adapter.Caps{}, func(c *Config) {
		c.CheckAccount = func(store.Q, Command) error { return nil }
	})
	fakeGH, _ := filepath.Abs("../../demo/fake-gh")
	devlane.UseAccounts(e.sv.S.DB, fakeGH)
	t.Cleanup(func() { devlane.UseAccounts(nil, "") })

	e.submit("Add hello.txt")
	e.tick()
	if r := e.launches(1); r.Spec.GHShim != "" {
		t.Fatalf("a lane with no account got a gh shim at %s", r.Spec.GHShim)
	}

	id := e.submit("Add bye.txt")
	if err := devlane.SetRepoAccount(e.sv.S.DB, e.repo, "bob"); err != nil {
		t.Fatal(err)
	}
	e.tick()
	r := e.launches(2)
	if r.Spec.LaneID != id || r.Spec.GHShim != filepath.Join(r.Spec.RunDir, "gh-shim") {
		t.Fatalf("lane %s's run: gh shim %q", r.Spec.LaneID, r.Spec.GHShim)
	}
	script, err := os.ReadFile(filepath.Join(r.Spec.GHShim, "gh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"real='" + fakeGH + "'", "--hostname 'github.com' --user 'bob'", "export GH_TOKEN="} {
		if !strings.Contains(string(script), want) {
			t.Errorf("the shim has no %q:\n%s", want, script)
		}
	}

	// An Enterprise Server repo's shim reads the token for its host and
	// hands it over in GH_ENTERPRISE_TOKEN, which gh reads for that host.
	// Its https origin makes the lane's fetch read carol's token too.
	ghDir := t.TempDir()
	t.Setenv("FAKE_GH_DIR", ghDir)
	os.MkdirAll(filepath.Join(ghDir, "accounts"), 0o700)
	os.WriteFile(filepath.Join(ghDir, "accounts", "carol"), []byte("tok-carol\n"), 0o600)
	if err := e.reregister(&store.Repo{Name: "web", Path: e.repo, Origin: "https://ghe.example.com/o/r.git"}); err != nil {
		t.Fatal(err)
	}
	if err := devlane.SetRepoAccount(e.sv.S.DB, e.repo, "carol"); err != nil {
		t.Fatal(err)
	}
	id = e.submit("Add ghes.txt")
	e.tick()
	r = e.launches(3)
	if r.Spec.LaneID != id || r.Spec.GHShim == "" {
		t.Fatalf("lane %s's run: gh shim %q", r.Spec.LaneID, r.Spec.GHShim)
	}
	if script, err = os.ReadFile(filepath.Join(r.Spec.GHShim, "gh")); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--hostname 'ghe.example.com' --user 'carol'", "export GH_ENTERPRISE_TOKEN="} {
		if !strings.Contains(string(script), want) {
			t.Errorf("the shim has no %q:\n%s", want, script)
		}
	}
	if strings.Contains(string(script), "export GH_TOKEN=") {
		t.Errorf("an Enterprise Server shim sets GH_TOKEN:\n%s", script)
	}
}
