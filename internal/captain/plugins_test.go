package captain

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pluginCheck compares the installed agent-kernel copy with its clone byte
// for byte, and factory-captain by version, and only warns.
func TestPluginCheck(t *testing.T) {
	type tree map[string]string
	ak := tree{".claude-plugin/plugin.json": `{"name":"agent-kernel"}`, "agents/captain.md": "captain", "hooks/hooks.json": "{}"}
	fc := func(v string) tree {
		return tree{".claude-plugin/plugin.json": `{"name":"factory-captain","version":"` + v + `"}`}
	}
	with := func(base tree, kv ...string) tree {
		out := tree{}
		for k, v := range base {
			out[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			if kv[i+1] == "" {
				delete(out, kv[i])
			} else {
				out[kv[i]] = kv[i+1]
			}
		}
		return out
	}
	const records = `{"version":2,"plugins":{
		"agent-kernel@agent-kernel":[{"scope":"project","installPath":"INSTALL/other","version":"0.5.0"},{"scope":"user","installPath":"INSTALL/ak","version":"0.5.0"}],
		"factory-captain@software-factory-skills":[{"scope":"user","installPath":"INSTALL/fc","version":"0.4.0"}]}}`
	const markets = `{"agent-kernel":{"installLocation":"MKT/ak"},"software-factory-skills":{"installLocation":"MKT/sfs"}}`
	for _, tc := range []struct {
		name               string
		records, markets   string
		installed, clone   tree
		installFC, cloneFC tree
		status             string // "" means no check
		want, not          []string
	}{
		{name: "identical", installed: ak, clone: ak, installFC: fc("0.4.0"), cloneFC: fc("0.4.0"), status: Pass,
			want: []string{"agent-kernel@agent-kernel matches", "factory-captain@software-factory-skills matches"}},
		{name: "one file differs", installed: ak, clone: with(ak, "hooks/hooks.json", `{"PreCompact":[]}`), installFC: fc("0.4.0"), cloneFC: fc("0.4.0"),
			status: Warn, want: []string{"(hooks/hooks.json)", "install/ak differs", "claude plugin update agent-kernel@agent-kernel -s user", "/reload-plugins"},
			not: []string{"software-factory-skills"}},
		{name: "bookkeeping only", installed: with(ak, ".in_use/123", "x", ".orphaned_at", "1798226557620"), clone: ak, installFC: fc("0.4.0"), cloneFC: fc("0.4.0"), status: Pass},
		{name: "many differ", installed: with(ak, "agents/captain.md", "", "a", "1", "b", "2"), clone: with(ak, "c", "3"), installFC: fc("0.4.0"), cloneFC: fc("0.4.0"),
			status: Warn, want: []string{"(a, agents/captain.md, b and 1 more)"}, not: []string{"(a, agents/captain.md, b, c"}},
		{name: "factory-captain behind", installed: ak, clone: ak, installFC: fc("0.4.0"), cloneFC: fc("0.4.1"),
			status: Warn, want: []string{"factory-captain@software-factory-skills: installed version 0.4.0, marketplace clone has 0.4.1",
				"`claude plugin marketplace update software-factory-skills && claude plugin update factory-captain@software-factory-skills -s user`"},
			not: []string{"agent-kernel@agent-kernel"}},
		{name: "both behind", installed: ak, clone: with(ak, "x", "1"), installFC: fc("0.4.0"), cloneFC: fc("0.4.1"), status: Warn,
			want: []string{"`claude plugin marketplace update agent-kernel && claude plugin update agent-kernel@agent-kernel -s user && " +
				"claude plugin marketplace update software-factory-skills && claude plugin update factory-captain@software-factory-skills -s user`"}},
		// A user without software-factory-skills gets no command for it,
		// which would fail on the missing marketplace.
		{name: "only agent-kernel installed", records: `{"plugins":{"agent-kernel@agent-kernel":[{"scope":"user","installPath":"INSTALL/ak"}]}}`,
			markets: `{"agent-kernel":{"installLocation":"MKT/ak"}}`, installed: ak, clone: with(ak, "x", "1"), status: Warn,
			want: []string{"agent-kernel@agent-kernel: the installed copy", "`claude plugin marketplace update agent-kernel && claude plugin update agent-kernel@agent-kernel -s user`"},
			not:  []string{"software-factory-skills", "factory-captain"}},
		{name: "marketplace missing", markets: `{"software-factory-skills":{"installLocation":"MKT/sfs"}}`, installed: ak, clone: ak,
			installFC: fc("0.4.0"), cloneFC: fc("0.4.0"), status: Warn,
			want: []string{"agent-kernel@agent-kernel: no agent-kernel marketplace", "claude plugin install"}, not: []string{"claude plugin update"}},
		{name: "no records", records: "-", installed: ak, clone: with(ak, "x", "1")},
		{name: "neither plugin installed", records: `{"version":2,"plugins":{}}`},
		{name: "malformed records", records: `{"plugins":`, status: Warn, want: []string{"can't read Claude Code's plugin records: unexpected end of JSON input"}},
		{name: "malformed marketplaces", markets: `[`, status: Warn, want: []string{"can't read Claude Code's plugin records"}},
		{name: "clone missing", installed: ak, installFC: fc("0.4.0"), cloneFC: fc("0.4.0"), status: Warn, want: []string{"agent-kernel@agent-kernel: ", "no such file"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			cfg := filepath.Join(root, "claude")
			install, mkt := filepath.Join(root, "install"), filepath.Join(root, "mkt")
			write := func(dir string, files tree) {
				for p, body := range files {
					f := filepath.Join(dir, filepath.FromSlash(p))
					if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			write(filepath.Join(install, "ak"), tc.installed)
			write(filepath.Join(install, "fc"), tc.installFC)
			write(filepath.Join(mkt, "ak", "plugins", "agent-kernel"), tc.clone)
			write(filepath.Join(mkt, "sfs", "plugins", "factory-captain"), tc.cloneFC)
			fill := func(s, def string) string {
				if s == "" {
					s = def
				}
				return strings.NewReplacer("INSTALL", install, "MKT", mkt).Replace(s)
			}
			plugins := tree{"known_marketplaces.json": fill(tc.markets, markets)}
			if tc.records != "-" {
				plugins["installed_plugins.json"] = fill(tc.records, records)
			}
			write(filepath.Join(cfg, "plugins"), plugins)

			c := pluginCheck(cfg)
			if tc.status == "" {
				if c != nil {
					t.Fatalf("want no check, got %+v", c)
				}
				return
			}
			if c == nil {
				t.Fatal("no check")
			}
			if c.Name != "plugin" || c.Status != tc.status || c.Scope != ScopeInfo || !c.Optional {
				t.Fatalf("got %+v, want plugin %s, info scope, optional", c, tc.status)
			}
			if (c.Status == Pass) != (c.Fix == "") {
				t.Fatalf("status %s with fix %q", c.Status, c.Fix)
			}
			text := c.Detail + "\n" + c.Fix
			for _, w := range tc.want {
				if !strings.Contains(text, w) {
					t.Errorf("lacks %q:\n%s", w, text)
				}
			}
			for _, n := range tc.not {
				if strings.Contains(text, n) {
					t.Errorf("has %q:\n%s", n, text)
				}
			}
		})
	}
}
