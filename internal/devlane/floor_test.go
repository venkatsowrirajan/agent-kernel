package devlane

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFloorGaps(t *testing.T) {
	t.Cleanup(func() { lookPath = exec.LookPath })
	lookPath = func(f string) (string, error) {
		if f == "go" {
			return "", errors.New("not found")
		}
		return f, nil
	}
	bare := t.TempDir()
	mk := filepath.Join(t.TempDir(), "my repo")
	if err := os.Mkdir(mk, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(mk, "Makefile"), "test:\n")
	gomod := t.TempDir()
	write(t, filepath.Join(gomod, "go.mod"), "module x\n")
	mixed := t.TempDir()
	write(t, filepath.Join(mixed, "go.mod"), "module x\n")
	write(t, filepath.Join(mixed, "package.json"), `{"scripts":{"test":"jest"}}`)
	cases := []struct {
		name string
		rc   RepoConfig
		dir  string
		want []string // "reason => fix"
	}{
		{name: "meets", rc: RepoConfig{Review: true}, dir: mk},
		// Review is off by default, so a repo with no settings is below that half.
		{name: "review off by default", dir: mk, want: []string{
			"review is off for this repo's lanes => ak checks -repo '" + mk + "' -review on"}},
		{name: "saved", rc: RepoConfig{Review: true, Checks: []string{"true"}}, dir: bare},
		{name: "nothing", dir: bare, want: []string{
			"review is off for this repo's lanes => ak checks -repo " + bare + " -review on",
			"no checks are saved and none are detected in the checkout, so each lane parks to ask before it delivers => ak checks -repo " + bare + " -set CMD"}},
		{name: "review off", rc: RepoConfig{NoReview: true}, dir: mk, want: []string{
			"review is off for this repo's lanes => ak checks -repo '" + mk + "' -review on"}},
		{name: "off detectable", rc: RepoConfig{Review: true, NoChecks: true}, dir: mk, want: []string{
			"checks are turned off for this repo => ak checks -repo '" + mk + "' -auto"}},
		{name: "off nothing to detect", rc: RepoConfig{Review: true, NoChecks: true}, dir: bare, want: []string{
			"checks are turned off for this repo => ak checks -repo " + bare + " -set CMD"}},
		{name: "detected tool missing", rc: RepoConfig{Review: true}, dir: gomod, want: []string{
			"go.mod found but go is not on PATH, so its checks fail => put go on the supervisor's PATH, or ak checks -repo " + gomod + " -set CMD"}},
		{name: "detected tool missing, others run", rc: RepoConfig{Review: true}, dir: mixed, want: []string{
			"go.mod found but go is not on PATH, so its checks fail => put go on the supervisor's PATH"}},
		{name: "saved tool missing, others run", rc: RepoConfig{Review: true, Checks: []string{"true", "ak-no-such-tool test"}}, dir: bare, want: []string{
			"check `ak-no-such-tool test` can't run: ak-no-such-tool is not on PATH, so the checks fail => put ak-no-such-tool on the supervisor's PATH"}},
		{name: "saved tool missing, none run", rc: RepoConfig{Review: true, Checks: []string{"ak-no-such-tool test"}}, dir: bare, want: []string{
			"check `ak-no-such-tool test` can't run: ak-no-such-tool is not on PATH, so the checks fail => put ak-no-such-tool on the supervisor's PATH, or ak checks -repo " + bare + " -set CMD"}},
	}
	for _, c := range cases {
		var got []string
		for _, g := range FloorGaps(c.rc, c.dir) {
			got = append(got, g.Reason+" => "+g.Fix)
		}
		if strings.Join(got, "\n") != strings.Join(c.want, "\n") {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}
