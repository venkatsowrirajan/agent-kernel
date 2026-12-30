package devlane

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestRunnerLost(t *testing.T) {
	const lost = "The hosted runner: GitHub Actions 12 lost communication with the server. Anything in your workflow " +
		"that terminates the runner process, starves it for CPU/Memory, or blocks its network access can cause this error."
	for _, c := range []struct {
		name string
		job  CIJob
		want bool
	}{
		{"cancelled before any step", CIJob{Conclusion: "cancelled"}, true},
		{"cancelled, steps never finished", CIJob{Conclusion: "cancelled", Steps: []string{"", ""}}, true},
		{"not acquired", CIJob{Conclusion: "cancelled", Steps: []string{"success", "cancelled"},
			Notes: []string{"The job was not acquired by Runner of type hosted even after multiple attempts"}}, true},
		{"cancelled after steps ran", CIJob{Conclusion: "cancelled", Steps: []string{"success", "cancelled"}}, false},
		{"runner lost", CIJob{Conclusion: "failure", Steps: []string{"success", ""}, Notes: []string{lost}}, true},
		{"runner lost, but a step failed", CIJob{Conclusion: "failure", Steps: []string{"failure"},
			Notes: []string{lost}}, false},
		{"plain failure", CIJob{Conclusion: "failure", Steps: []string{"success", "failure"}}, false},
		{"failure, no note", CIJob{Conclusion: "failure", Steps: []string{"success", ""},
			Notes: []string{"Process completed with exit code 1."}}, false},
		{"timed out", CIJob{Conclusion: "timed_out", Notes: []string{lost}}, false},
		{"success", CIJob{Conclusion: "success"}, false},
		{"running", CIJob{}, false},
	} {
		if got := c.job.RunnerLost(); got != c.want {
			t.Errorf("%s: RunnerLost %v, want %v", c.name, got, c.want)
		}
	}
}

// RunJobs reads a run's latest jobs, and annotations only for a job whose
// runner loss they decide; RerunJob reruns one job of the run.
func TestRunJobsRecorded(t *testing.T) {
	gh, log, script := scriptedGH(t, "agent-kernel")
	ctx, dir := t.Context(), t.TempDir()
	const url = "https://github.com/venkatsowrirajan/agent-kernel/pull/211"
	const r = "api repos/venkatsowrirajan/agent-kernel/"
	script.set(r+"actions/runs/55/jobs?filter=latest&per_page=100", `{"total_count":4,"jobs":[`+
		`{"id":1,"run_id":55,"run_attempt":2,"name":"test","status":"completed","conclusion":"success",`+
		`"steps":[{"name":"go test","conclusion":"success"}]},`+
		`{"id":2,"run_id":55,"run_attempt":2,"name":"macos","status":"completed","conclusion":"cancelled","steps":[]},`+
		`{"id":3,"run_id":55,"run_attempt":2,"name":"race","status":"completed","conclusion":"failure",`+
		`"steps":[{"name":"checkout","conclusion":"success"},{"name":"go test","conclusion":null}]},`+
		`{"id":4,"run_id":55,"run_attempt":2,"name":"vet","status":"completed","conclusion":"failure",`+
		`"steps":[{"name":"go vet","conclusion":"failure"}]}]}`)
	script.set(r+"check-runs/3/annotations?per_page=100",
		`[{"path":".github","annotation_level":"failure","message":"The hosted runner lost communication with the server."}]`)
	jobs, err := gh.RunJobs(ctx, dir, url, 55)
	if err != nil {
		t.Fatal(err)
	}
	want := []CIJob{
		{ID: 1, Name: "test", Attempt: 2, Conclusion: "success", Steps: []string{"success"}},
		{ID: 2, Name: "macos", Attempt: 2, Conclusion: "cancelled", Steps: []string{}},
		{ID: 3, Name: "race", Attempt: 2, Conclusion: "failure", Steps: []string{"success", ""},
			Notes: []string{"The hosted runner lost communication with the server."}},
		{ID: 4, Name: "vet", Attempt: 2, Conclusion: "failure", Steps: []string{"failure"}},
	}
	if !reflect.DeepEqual(jobs, want) {
		t.Fatalf("got  %+v\nwant %+v", jobs, want)
	}
	var lost []string
	for _, j := range jobs {
		if j.RunnerLost() {
			lost = append(lost, j.Name)
		}
	}
	if !reflect.DeepEqual(lost, []string{"macos", "race"}) {
		t.Fatalf("lost %q", lost)
	}
	b, _ := os.ReadFile(log)
	if strings.Contains(string(b), "check-runs/4/annotations") || strings.Contains(string(b), "check-runs/2/annotations") {
		t.Fatalf("read annotations no loss needs:\n%s", b)
	}

	if err := gh.RerunJob(ctx, dir, url, 55, 2); err == nil {
		t.Fatal("an unrouted rerun succeeded")
	}
	script.set("run rerun 55 --job 2 -R github.com/venkatsowrirajan/agent-kernel", "")
	if err := gh.RerunJob(ctx, dir, url, 55, 2); err != nil {
		t.Fatal(err)
	}
}
