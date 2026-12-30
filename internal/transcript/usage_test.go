package transcript

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The usage fixtures are one session resumed across two runs: the first
// ends at 10:10 (endFirst), the second at 11:00 (endSecond). Like the prose
// fixtures, they copy the shape of real lines, with the parts the reader
// doesn't use cut.
const (
	endFirst  = 1798539000 // 2026-12-29T10:10:00Z
	endSecond = 1798542000 // 2026-12-29T11:00:00Z
)

func TestUsageClaude(t *testing.T) {
	path := filepath.Join("testdata", "claude-usage.jsonl")
	first := ReadUsage(context.Background(), path, Claude, 0, endFirst)
	// msg_A counts once though it has two lines, the subagent's tokens
	// count but not its model or effort, and the <synthetic> line counts
	// for nothing.
	want := &Usage{Status: UsageOK, Model: "claude-opus-5-6", Effort: "high", InputTokens: 6, OutputTokens: 35,
		CacheReadTokens: 250, CacheWriteTokens: 60, CostUSD: 0.25}
	if !reflect.DeepEqual(first, want) {
		t.Errorf("first run:\n got %+v\nwant %+v", first, want)
	}
	second := ReadUsage(context.Background(), path, Claude, endFirst, endSecond)
	want = &Usage{Status: UsageOK, Model: "claude-opus-5-6", Effort: "medium", InputTokens: 5, OutputTokens: 70,
		CacheReadTokens: 500, CacheWriteTokens: 20, CostUSD: 0.5, Compactions: 1,
		ModelChanges: []ModelChange{{From: "claude-opus-5-5", To: "claude-opus-5-6", Source: "observed"}}}
	if !reflect.DeepEqual(second, want) {
		t.Errorf("second run:\n got %+v\nwant %+v", second, want)
	}
	sumsToWhole(t, path, Claude, first, second)
}

func TestUsageCopilot(t *testing.T) {
	path := filepath.Join("testdata", "copilot-usage.jsonl")
	first := ReadUsage(context.Background(), path, Copilot, 0, endFirst)
	// The startup model_change names the model it started on, so it's no
	// change.
	want := &Usage{Status: UsageOK, Model: "claude-opus-5.5", Effort: "medium", InputTokens: 13, OutputTokens: 30,
		CacheReadTokens: 200, CacheWriteTokens: 150, NanoAIU: 1500, PremiumRequests: 2}
	if !reflect.DeepEqual(first, want) {
		t.Errorf("first run:\n got %+v\nwant %+v", first, want)
	}
	// u3 is written twice and counts once.
	second := ReadUsage(context.Background(), path, Copilot, endFirst, endSecond)
	want = &Usage{Status: UsageOK, Model: "gpt-6.1-sol", Effort: "high", InputTokens: 5, OutputTokens: 30,
		CacheReadTokens: 40, CacheWriteTokens: 10, NanoAIU: 2500, PremiumRequests: 1, Compactions: 1,
		ModelChanges: []ModelChange{{From: "claude-opus-5.5", To: "gpt-6.1-sol", Source: "managed_settings"}}}
	if !reflect.DeepEqual(second, want) {
		t.Errorf("second run:\n got %+v\nwant %+v", second, want)
	}
	sumsToWhole(t, path, Copilot, first, second)
}

// sumsToWhole checks that the two runs of a resumed session add up to the
// whole file read at once, so no message counts twice or not at all.
func sumsToWhole(t *testing.T, path string, f Format, a, b *Usage) {
	t.Helper()
	whole := ReadUsage(context.Background(), path, f, 0, endSecond)
	sum := Usage{InputTokens: a.InputTokens + b.InputTokens, OutputTokens: a.OutputTokens + b.OutputTokens,
		CacheReadTokens: a.CacheReadTokens + b.CacheReadTokens, CacheWriteTokens: a.CacheWriteTokens + b.CacheWriteTokens,
		CostUSD: a.CostUSD + b.CostUSD, NanoAIU: a.NanoAIU + b.NanoAIU, PremiumRequests: a.PremiumRequests + b.PremiumRequests,
		Compactions: a.Compactions + b.Compactions}
	got := Usage{InputTokens: whole.InputTokens, OutputTokens: whole.OutputTokens, CacheReadTokens: whole.CacheReadTokens,
		CacheWriteTokens: whole.CacheWriteTokens, CostUSD: whole.CostUSD, NanoAIU: whole.NanoAIU,
		PremiumRequests: whole.PremiumRequests, Compactions: whole.Compactions}
	if !reflect.DeepEqual(got, sum) {
		t.Errorf("the runs add up to %+v, the whole file is %+v", sum, got)
	}
}

func TestUsageBadFiles(t *testing.T) {
	dir := t.TempDir()
	good, err := os.ReadFile(filepath.Join("testdata", "claude-usage.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(good), "\n")
	write := func(name, s string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// The second run's last reply, cut off mid-line.
	cut := strings.Join(lines[:11], "") + lines[11][:len(lines[11])/2]
	malformed := strings.Join(lines[:4], "") + "not json\n" + strings.Join(lines[4:], "")
	huge := write("huge.jsonl", string(good))
	f, err := os.OpenFile(huge, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Sparse: no disk, and no newline, so the read stops at maxLine.
	if err := f.Truncate(MaxUsageBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()

	for _, tc := range []struct {
		name, path, status, detail string
		output                     int64
	}{
		{"missing", filepath.Join(dir, "none.jsonl"), UsageMissing, "no such file", 0},
		{"cut", write("cut.jsonl", cut), UsagePartial, "the last line has no newline", 30},
		{"malformed", write("malformed.jsonl", malformed), UsagePartial, "1 lines weren't JSON", 70},
		{"huge", huge, UsagePartial, "read the first 67108864 of 67108865 bytes; stopped at a line over 8388608 bytes", 70},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := ReadUsage(context.Background(), tc.path, Claude, endFirst, endSecond)
			if u.Status != tc.status || !strings.Contains(u.Detail, tc.detail) || u.OutputTokens != tc.output {
				t.Errorf("got status %q detail %q output %d, want %q %q %d", u.Status, u.Detail, u.OutputTokens,
					tc.status, tc.detail, tc.output)
			}
		})
	}
}

// A read that is told to stop does, and says so.
func TestUsageCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	u := ReadUsage(ctx, filepath.Join("testdata", "claude-usage.jsonl"), Claude, 0, endSecond)
	if u.Status != UsagePartial || !strings.Contains(u.Detail, "stopped: context canceled") {
		t.Fatalf("got %+v", u)
	}
}
