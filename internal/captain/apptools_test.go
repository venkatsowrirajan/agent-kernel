package captain

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/app"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

func appService(t *testing.T, apps ...app.CaptainExtension) *Service {
	t.Helper()
	home := t.TempDir()
	s, err := store.Open(filepath.Join(home, "ak.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return &Service{S: s, Home: home, Apps: apps}
}

// echoApp is a fake app with one tool that says its word back, and refuses
// an empty one.
func echoApp(name string, tools ...string) app.CaptainExtension {
	a := app.CaptainExtension{App: name}
	for _, n := range tools {
		a.Tools = append(a.Tools, app.CaptainTool{Name: n, Description: "Say a word back.", ReadOnly: true,
			Input: json.RawMessage(`{"type":"object","properties":{"word":{"type":"string"}}}`),
			Call: func(_ context.Context, args json.RawMessage) (string, error) {
				var in struct{ Word string }
				if err := json.Unmarshal(args, &in); err != nil {
					return "", err
				}
				if in.Word == "" {
					return "", errors.New("no word")
				}
				return "echo " + in.Word, nil
			}})
	}
	return a
}

// An app's tool is listed next to the kernel's and runs, and its error comes
// back as a tool error.
func TestAppTools(t *testing.T) {
	c := connect(t, appService(t, echoApp("echo", "echo_say")))
	res, err := c.cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var found, kernel bool
	for _, tl := range res.Tools {
		switch tl.Name {
		case "echo_say":
			found = true
			if tl.Description != "Say a word back." || tl.Annotations == nil || !tl.Annotations.ReadOnlyHint {
				t.Errorf("echo_say listed as %+v", tl)
			}
		case "submit_task":
			kernel = true
		}
	}
	if !found || !kernel {
		t.Fatalf("app tool listed %v, kernel tool listed %v", found, kernel)
	}
	c.ok("echo_say", map[string]any{"word": "hi"}, "echo hi")
	if out, isErr := c.call("echo_say", nil); !isErr || out != "no word" {
		t.Fatalf("empty word: %q, error %v", out, isErr)
	}
}

// A tool name already taken, by the kernel or another app, fails the start
// with both names, as does a tool the kernel can't mount.
func TestAppToolClash(t *testing.T) {
	for _, c := range []struct {
		apps []app.CaptainExtension
		want []string
	}{
		{[]app.CaptainExtension{echoApp("echo", "submit_task")},
			[]string{"app echo's captain tool submit_task", "the kernel's tool submit_task"}},
		{[]app.CaptainExtension{echoApp("echo", "echo_say"), echoApp("other", "echo_say")},
			[]string{"app other's captain tool echo_say", "app echo's tool echo_say"}},
		{[]app.CaptainExtension{{App: "echo", Tools: []app.CaptainTool{{Name: "echo_say",
			Input: json.RawMessage(`{"type":"string"}`), Call: echoApp("x", "x").Tools[0].Call}}}},
			[]string{"app echo", `input schema has type "string"`}},
	} {
		_, err := NewServer(appService(t, c.apps...), "test")
		if err == nil {
			t.Fatalf("%+v started", c.apps)
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("error %q lacks %q", err, w)
			}
		}
	}
}

// Every kernel tool the server lists, post_review among them, keeps its name
// from an app.
func TestAppToolClashEveryKernelTool(t *testing.T) {
	res, err := connect(t, appService(t)).cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var post bool
	for _, tl := range res.Tools {
		post = post || tl.Name == "post_review"
		_, err := NewServer(appService(t, echoApp("echo", tl.Name)), "test")
		if err == nil || !strings.Contains(err.Error(), "the kernel's tool "+tl.Name) {
			t.Errorf("app tool %s: %v", tl.Name, err)
		}
	}
	if !post {
		t.Fatal("post_review not listed")
	}
}

// App tools leave the server's instructions as the kernel writes them.
func TestInstructionsWithAppTools(t *testing.T) {
	c := connect(t, appService(t, echoApp("echo", "echo_say")))
	if ins := c.cs.InitializeResult().Instructions; !strings.HasPrefix(ins, instructions) || strings.Contains(ins, "echo_say") {
		t.Fatalf("instructions:\n%s", ins)
	}
}
