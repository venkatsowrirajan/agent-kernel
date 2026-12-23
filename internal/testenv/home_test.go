package testenv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewHomeIsPrivate(t *testing.T) {
	h := NewHome(t)
	if real, err := os.UserHomeDir(); err == nil && strings.HasPrefix(h.Dir, filepath.Join(real, ".agent-kernel")) {
		t.Fatalf("home %s is under the user's kernel home", h.Dir)
	}
	if h.Env() != "AK_HOME="+h.Dir || filepath.Dir(h.DBPath()) != h.Dir {
		t.Fatalf("env %q, db %q", h.Env(), h.DBPath())
	}
	h.CheckDB(t, h.DBPath())
	if NewHome(t).Dir == h.Dir {
		t.Fatal("two homes share a directory")
	}
}

func TestEnvHas(t *testing.T) {
	for _, c := range []struct {
		env  []string
		want bool
	}{
		{[]string{"AK_HOME=/a"}, true},
		{[]string{"AK_HOME=/b"}, false},
		{[]string{"AK_HOME=/a", "AK_HOME=/b"}, false},
		{[]string{"AK_HOME=/b", "AK_HOME=/a"}, true},
		{nil, false},
	} {
		if got := envHas(c.env, "AK_HOME=/a"); got != c.want {
			t.Errorf("envHas(%q) = %v", c.env, got)
		}
	}
}

func TestWithin(t *testing.T) {
	for path, want := range map[string]bool{"/h/ak.db": true, "/h": true, "/h2/ak.db": false, "/ak.db": false} {
		if within("/h", path) != want {
			t.Errorf("within(/h, %s) != %v", path, want)
		}
	}
}
