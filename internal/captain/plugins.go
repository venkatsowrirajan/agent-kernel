package captain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// pluginUpdate is the command line that refreshes a plugin from its
// marketplace.
func pluginUpdate(name, market string) string {
	return "claude plugin marketplace update " + market + " && claude plugin update " + name + "@" + market + " -s user"
}

// installedPlugin is one install of a plugin in installed_plugins.json.
type installedPlugin struct {
	Scope       string `json:"scope"`
	InstallPath string `json:"installPath"`
	Version     string `json:"version"`
}

// pluginCheck says whether the captain plugins Claude Code loads from its
// config dir cfg match their marketplace clones. A session loads the copy
// installed_plugins.json names, which a pull of the clone doesn't change,
// and the copy's recorded gitCommitSha can move on while its files stay
// old, so agent-kernel's files are compared byte for byte. factory-captain
// is compared by version only: content drift needs a release to fix.
// It returns nil when Claude Code has installed no plugins. It only reads
// files.
func pluginCheck(cfg string) *Check {
	dir := filepath.Join(cfg, "plugins")
	b, err := os.ReadFile(filepath.Join(dir, "installed_plugins.json"))
	if os.IsNotExist(err) {
		return nil
	}
	c := &Check{Name: "plugin", Status: Warn, Scope: ScopeInfo, Optional: true}
	var installed struct {
		Plugins map[string][]installedPlugin `json:"plugins"`
	}
	var markets map[string]struct {
		InstallLocation string `json:"installLocation"`
	}
	if err == nil {
		err = json.Unmarshal(b, &installed)
	}
	if err == nil {
		b, err = os.ReadFile(filepath.Join(dir, "known_marketplaces.json"))
		if err == nil {
			err = json.Unmarshal(b, &markets)
		}
	}
	if err != nil {
		c.Detail = "can't read Claude Code's plugin records: " + err.Error()
		c.Fix = "check " + dir + ", or reinstall the plugin"
		return c
	}

	// stale says how each out-of-date plugin differs, and update holds the
	// commands that refresh them, so the fix names only installed plugins.
	var stale, update, ok []string
	for _, p := range []struct{ name, market string }{{"agent-kernel", "agent-kernel"}, {"factory-captain", "software-factory-skills"}} {
		key := p.name + "@" + p.market
		entries := installed.Plugins[key]
		if len(entries) == 0 {
			continue
		}
		// The user-scope install is the one a captain session loads.
		e := entries[0]
		if i := slices.IndexFunc(entries, func(e installedPlugin) bool { return e.Scope == "user" }); i >= 0 {
			e = entries[i]
		}
		clone := markets[p.market].InstallLocation
		if clone == "" {
			// An update would fail on the missing marketplace too.
			stale = append(stale, fmt.Sprintf("%s: no %s marketplace in known_marketplaces.json", key, p.market))
			continue
		}
		src := filepath.Join(clone, "plugins", p.name)
		var why string
		if p.name == "agent-kernel" {
			why = filesDiffer(e, src)
		} else {
			why = versionDiffers(e, src)
		}
		if why == "" {
			ok = append(ok, key+" matches "+src)
			continue
		}
		stale = append(stale, key+": "+why)
		update = append(update, pluginUpdate(p.name, p.market))
	}
	switch {
	case len(stale) > 0:
		c.Detail = strings.Join(stale, "; ")
		c.Fix = "reinstall the plugin from its marketplace (`claude plugin install <plugin>@<marketplace> -s user`), then /reload-plugins or start a new session"
		if len(update) > 0 {
			c.Fix = "run `" + strings.Join(update, " && ") + "`, then /reload-plugins or start a new session"
		}
	case len(ok) > 0:
		c.Status, c.Detail = Pass, strings.Join(ok, "; ")
	default:
		return nil
	}
	return c
}

// filesDiffer says how the files of install e differ from the clone's copy
// at src, "" when they don't.
func filesDiffer(e installedPlugin, src string) string {
	diff, err := treeDiff(e.InstallPath, src)
	switch {
	case err != nil:
		return err.Error()
	case len(diff) == 0:
		return ""
	}
	more := ""
	if len(diff) > 3 {
		more = fmt.Sprintf(" and %d more", len(diff)-3)
		diff = diff[:3]
	}
	return fmt.Sprintf("the installed copy %s differs from %s (%s%s)", e.InstallPath, src, strings.Join(diff, ", "), more)
}

// versionDiffers says how install e's version differs from the one in the
// clone's plugin.json at src, "" when it doesn't.
func versionDiffers(e installedPlugin, src string) string {
	var m struct {
		Version string `json:"version"`
	}
	b, err := os.ReadFile(filepath.Join(src, ".claude-plugin", "plugin.json"))
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	switch {
	case err != nil:
		return err.Error()
	case m.Version != e.Version:
		return fmt.Sprintf("installed version %s, marketplace clone has %s", e.Version, m.Version)
	}
	return ""
}

// treeDiff lists the paths, relative and sorted, whose contents differ
// between the trees at a and b or that only one of them has. Claude Code's
// own bookkeeping, .in_use and .orphaned_at, doesn't count.
func treeDiff(a, b string) ([]string, error) {
	fa, err := treeFiles(a)
	if err != nil {
		return nil, err
	}
	fb, err := treeFiles(b)
	if err != nil {
		return nil, err
	}
	var diff []string
	for p, x := range fa {
		if y, ok := fb[p]; !ok || !bytes.Equal(x, y) {
			diff = append(diff, p)
		}
	}
	for p := range fb {
		if _, ok := fa[p]; !ok {
			diff = append(diff, p)
		}
	}
	slices.Sort(diff)
	return diff, nil
}

// treeFiles reads every file under root, by slash-separated relative path.
// A symlink's content is its target.
func treeFiles(root string) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if top, _, _ := strings.Cut(rel, "/"); top == ".in_use" || top == ".orphaned_at" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			t, err := os.Readlink(p)
			files[rel] = []byte(t)
			return err
		case d.Type().IsRegular():
			b, err := os.ReadFile(p)
			files[rel] = b
			return err
		}
		return nil
	})
	return files, err
}
