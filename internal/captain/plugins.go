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

// pluginUninstall is the command line that removes a user-scope plugin.
func pluginUninstall(key string) string {
	return "claude plugin uninstall " + key + " -s user"
}

// installedPlugin is one install of a plugin in installed_plugins.json.
type installedPlugin struct {
	Scope       string `json:"scope"`
	InstallPath string `json:"installPath"`
}

// optionalCaptain is the factory-captain plugin's key. The captain's skill
// tool serves the pinned pack's captain skills, so the plugin is optional,
// and an installed copy only earns a note with its uninstall command.
const optionalCaptain = "factory-captain@software-factory-skills"

// pluginCheck says whether the agent-kernel plugin Claude Code loads from
// its config dir cfg matches its marketplace clone. A session loads the copy
// installed_plugins.json names, which a pull of the clone doesn't change,
// and the copy's recorded gitCommitSha can move on while its files stay
// old, so its files are compared byte for byte. An installed factory-captain
// is reported as optional, with the command that removes it, however old it
// is. It returns nil when neither plugin is installed. It only reads files.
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

	var details, fixes []string
	if d, fix := agentKernelCheck(installed.Plugins["agent-kernel@agent-kernel"], markets["agent-kernel"].InstallLocation); d != "" {
		details = append(details, d)
		if fix == "" {
			c.Status = Pass
		} else {
			fixes = append(fixes, fix)
		}
	}
	if len(installed.Plugins[optionalCaptain]) > 0 {
		c.Status = Warn
		details = append(details, optionalCaptain+" is optional now that the captain's skill tool serves the pinned skills pack")
		fixes = append(fixes, "to remove "+optionalCaptain+", run `"+pluginUninstall(optionalCaptain)+"`, then /reload-plugins or start a new session")
	}
	if len(details) == 0 {
		return nil
	}
	c.Detail, c.Fix = strings.Join(details, "; "), strings.Join(fixes, "; ")
	return c
}

// agentKernelCheck compares the agent-kernel installs in entries with the
// marketplace clone at clone. It returns what it found, "" when the plugin
// isn't installed, and the fix, "" when the installed copy matches.
func agentKernelCheck(entries []installedPlugin, clone string) (detail, fix string) {
	const key = "agent-kernel@agent-kernel"
	if len(entries) == 0 {
		return "", ""
	}
	if clone == "" {
		// An update would fail on the missing marketplace too.
		return key + ": no agent-kernel marketplace in known_marketplaces.json",
			"reinstall the plugin from its marketplace (`claude plugin install <plugin>@<marketplace> -s user`), then /reload-plugins or start a new session"
	}
	// The user-scope install is the one a captain session loads.
	e := entries[0]
	if i := slices.IndexFunc(entries, func(e installedPlugin) bool { return e.Scope == "user" }); i >= 0 {
		e = entries[i]
	}
	src := filepath.Join(clone, "plugins", "agent-kernel")
	if why := filesDiffer(e, src); why != "" {
		return key + ": " + why, "run `" + pluginUpdate("agent-kernel", "agent-kernel") + "`, then /reload-plugins or start a new session"
	}
	return key + " matches " + src, ""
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
