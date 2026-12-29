package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// Check refuses a captain tool the kernel couldn't mount or call.
func TestCaptainToolCheck(t *testing.T) {
	call := func(context.Context, json.RawMessage) (string, error) { return "", nil }
	if err := (CaptainTool{Name: "a", Call: call}).Check(); err != nil {
		t.Fatal(err)
	}
	if err := (CaptainTool{Name: "a", Call: call, Input: json.RawMessage(`{"type":"object"}`)}).Check(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		t    CaptainTool
		want string
	}{
		{CaptainTool{Call: call}, "no name"},
		{CaptainTool{Name: "a"}, "a has no Call"},
		{CaptainTool{Name: "a", Call: call, ReadOnly: true, Destructive: true}, "both"},
		{CaptainTool{Name: "a", Call: call, Input: json.RawMessage(`[]`)}, "input schema"},
		{CaptainTool{Name: "a", Call: call, Input: json.RawMessage(`{}`)}, `type ""`},
	} {
		if err := c.t.Check(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v, want %q", c.t, err, c.want)
		}
	}
}
