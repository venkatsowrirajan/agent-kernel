package skills

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
)

// Roles in the pack's registry.json. A role names the skills one kind of
// agent loads.
const (
	RoleDev     = "dev"
	RoleReview  = "review"
	RoleCaptain = "captain"
	// RolePRReview is the role a kernel-started PR review loads, when the
	// pack has it.
	RolePRReview = "review.pr"
)

// PackName is the name of every plugin the kernel builds, whatever the role,
// so a worker invokes a skill as factory:<skill>.
const PackName = "factory"

// PackDir is the dir under a run dir that holds the run's built plugin.
const PackDir = "pack"

// CaptainPlugin is the legacy captain plugin for a pack with no roles. The
// factory app's captain skill tool serves the captain role.
const CaptainPlugin = "factory-captain"

// legacyPlugins maps each role to its plugin in a pack with no roles.
var legacyPlugins = map[string]string{RoleDev: Plugin, RoleReview: ReviewerPlugin, RoleCaptain: CaptainPlugin}

// KindRole maps lane kinds to roles. Judges load no pack.
func KindRole(kind string) string {
	switch kind {
	case lane.KindDev:
		return RoleDev
	case lane.KindReport, lane.KindReview:
		return RoleReview
	}
	return ""
}

// skillName keeps a skill or plugin name to one plain path element.
var skillName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// ValidName reports whether name can name a skill.
func ValidName(name string) bool { return skillName.MatchString(name) }

// Skill is one skill a role carries: its name and its dir in the clone,
// relative to the clone's root.
type Skill struct {
	Name string
	Rel  string
}

// registry is the part of registry.json the kernel reads. The graph and
// each skill's moves stay raw until ReadGraph knows the graph's version, so
// a version the kernel doesn't know can't break a launch.
type registry struct {
	Graph  json.RawMessage `json:"graph"`
	Skills []registrySkill `json:"skills"`
	Roles  map[string]struct {
		Skills []string `json:"skills"`
	} `json:"roles"`
}

// registrySkill is one skill's entry in registry.json. Its moves and entry
// triggers stay raw, like the graph.
type registrySkill struct {
	Name   string          `json:"name"`
	Plugin string          `json:"plugin"`
	Next   json.RawMessage `json:"next"`
	Entry  json.RawMessage `json:"entry"`
}

// readRegistry reads the clone's registry.json. ok is false for a legacy
// pack: no registry, or one with no roles.
func readRegistry(dir string) (reg registry, ok bool, err error) {
	path := filepath.Join(dir, "registry.json")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return reg, false, nil
	} else if err != nil {
		return reg, false, err
	} else if !info.Mode().IsRegular() {
		return reg, false, fmt.Errorf("registry.json is not a regular file")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return reg, false, err
	}
	if err := json.Unmarshal(b, &reg); err != nil {
		return reg, false, fmt.Errorf("registry.json: %w", err)
	}
	if err := exactKeys(b, reflect.TypeFor[registry]()); err != nil {
		return registry{}, false, fmt.Errorf("registry.json: %w", err)
	}
	return reg, reg.Roles != nil, nil
}

// HasRole reports whether the clone at dir carries role: a role in its
// registry, or else the role's legacy plugin dir.
func HasRole(dir, role string) (bool, error) {
	reg, roles, err := readRegistry(dir)
	if err != nil {
		return false, err
	}
	if roles {
		_, ok := reg.Roles[role]
		return ok, nil
	}
	plugin := legacyPlugins[role]
	if plugin == "" {
		return false, nil
	}
	if _, err := os.Lstat(filepath.Join(dir, "plugins", plugin)); os.IsNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, nil
}

// RoleSkills lists the skills role carries in the clone at dir, sorted by
// name. A pack with roles finds each skill at skills/<name>, or else in the
// plugin its registry entry names. A legacy pack carries every skill dir in
// the role's plugin that holds a SKILL.md. Every path is checked with Lstat,
// and a symlink or a name outside [a-z0-9-] is refused.
func RoleSkills(dir, role string) ([]Skill, error) {
	reg, roles, err := readRegistry(dir)
	if err != nil {
		return nil, err
	}
	if !roles {
		return legacySkills(dir, role)
	}
	r, ok := reg.Roles[role]
	if !ok {
		return nil, invalidPluginError(fmt.Sprintf("registry.json has no role %s", role))
	}
	plugins := map[string]string{}
	for _, e := range reg.Skills {
		plugins[e.Name] = e.Plugin
	}
	var out []Skill
	for _, name := range r.Skills {
		if !ValidName(name) {
			return nil, fmt.Errorf("role %s: skill name %q isn't [a-z0-9-]", role, name)
		}
		rel := filepath.Join("skills", name)
		if _, err := os.Lstat(filepath.Join(dir, rel)); os.IsNotExist(err) {
			plugin := plugins[name]
			if !ValidName(plugin) {
				return nil, fmt.Errorf("role %s: skill %s has no skills/%s and no plugin to find it in", role, name, name)
			}
			rel = filepath.Join("plugins", plugin, "skills", name)
		} else if err != nil {
			return nil, err
		}
		if err := noLinks(dir, rel); err != nil {
			return nil, err
		}
		out = append(out, Skill{name, rel})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func legacySkills(dir, role string) ([]Skill, error) {
	plugin := legacyPlugins[role]
	if plugin == "" {
		return nil, invalidPluginError(fmt.Sprintf("the pack has no role %s", role))
	}
	rel := filepath.Join("plugins", plugin, "skills")
	empty := invalidPluginError(fmt.Sprintf("no skills in %s", filepath.ToSlash(rel)))
	if _, err := os.Lstat(filepath.Join(dir, rel)); os.IsNotExist(err) {
		return nil, empty
	}
	if err := noLinks(dir, rel); err != nil {
		return nil, err
	}
	info, err := os.Lstat(filepath.Join(dir, rel))
	if err != nil {
		return nil, err
	} else if !info.IsDir() {
		return nil, empty
	}
	entries, err := os.ReadDir(filepath.Join(dir, rel))
	if err != nil {
		return nil, err
	}
	var out []Skill
	for _, e := range entries {
		srel := filepath.Join(rel, e.Name())
		if e.Type()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("%s is a symlink", filepath.ToSlash(srel))
		}
		if !e.IsDir() {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, srel, "SKILL.md")); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		if !ValidName(e.Name()) {
			return nil, fmt.Errorf("%s: skill name %q isn't [a-z0-9-]", filepath.ToSlash(rel), e.Name())
		}
		out = append(out, Skill{e.Name(), srel})
	}
	if len(out) == 0 {
		return nil, empty
	}
	return out, nil
}

// noLinks refuses a symlink at rel or at any dir above it inside root.
func noLinks(root, rel string) error {
	p := root
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		p = filepath.Join(p, part)
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			r, _ := filepath.Rel(root, p)
			return fmt.Errorf("%s is a symlink", filepath.ToSlash(r))
		}
	}
	return nil
}

// validateRole checks that role carries at least one skill, that each has a
// SKILL.md with a name and a description in its frontmatter, and that each
// holds only dirs and regular files.
func validateRole(dir, tag, role string) error {
	list, err := RoleSkills(dir, role)
	if err != nil {
		var invalid invalidPluginError
		if errors.As(err, &invalid) {
			return invalidPluginError(fmt.Sprintf("tag %s: %s", tag, err))
		}
		return fmt.Errorf("tag %s: %w", tag, err)
	}
	if len(list) == 0 {
		return invalidPluginError(fmt.Sprintf("tag %s: role %s has no skills", tag, role))
	}
	for _, s := range list {
		if _, _, err := ReadSkill(dir, s); err != nil {
			return fmt.Errorf("tag %s: %w", tag, err)
		}
		if err := plainTree(dir, s.Rel); err != nil {
			return fmt.Errorf("tag %s: %w", tag, err)
		}
	}
	return nil
}

// plainTree refuses anything under rel that is not a dir or a regular file.
func plainTree(root, rel string) error {
	return filepath.WalkDir(filepath.Join(root, rel), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type().IsRegular() {
			return err
		}
		r, _ := filepath.Rel(root, p)
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink", filepath.ToSlash(r))
		}
		return fmt.Errorf("%s is not a regular file", filepath.ToSlash(r))
	})
}

// ReadSkill reads s's SKILL.md from the clone at dir and checks its
// frontmatter, returning the file and its description. A missing file or bad
// frontmatter is an invalidPluginError.
func ReadSkill(dir string, s Skill) (body []byte, description string, err error) {
	rel := filepath.Join(s.Rel, "SKILL.md")
	p := filepath.Join(dir, rel)
	info, err := os.Lstat(p)
	if os.IsNotExist(err) {
		return nil, "", invalidPluginError(fmt.Sprintf("%s has no SKILL.md", filepath.ToSlash(s.Rel)))
	} else if err != nil {
		return nil, "", err
	} else if info.Mode()&fs.ModeSymlink != 0 {
		return nil, "", fmt.Errorf("%s is a symlink", filepath.ToSlash(rel))
	} else if !info.Mode().IsRegular() {
		// A FIFO would block the read below.
		return nil, "", fmt.Errorf("%s is not a regular file", filepath.ToSlash(rel))
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, "", err
	}
	var meta struct{ Name, Description string }
	if frontmatter(b, &meta) != nil || meta.Name == "" || meta.Description == "" {
		return nil, "", invalidPluginError(fmt.Sprintf("%s has no frontmatter with a name and a description", filepath.ToSlash(rel)))
	}
	return b, meta.Description, nil
}

// frontmatter decodes a SKILL.md's YAML frontmatter into v.
func frontmatter(b []byte, v any) error {
	rest, ok := bytes.CutPrefix(b, []byte("---\n"))
	fm, _, closed := bytes.Cut(rest, []byte("\n---\n"))
	if !ok || !closed {
		return errors.New("no frontmatter between --- lines")
	}
	return yaml.Unmarshal(fm, v)
}

// Build writes role's plugin from p's checked clone into dst, replacing what
// was there: the kernel's own plugin.json and a copy of each of the role's
// skill dirs. Nothing else in the pack comes along, so no hooks, agents,
// commands or MCP servers. Every entry is checked with Lstat, and anything
// but a dir or a regular file is refused.
func Build(home string, p Pin, role, dst string) error {
	dir := Dir(home, p)
	if err := validateRole(dir, p.Tag, role); err != nil {
		return unavailable(p, err)
	}
	list, err := RoleSkills(dir, role)
	if err != nil {
		return unavailable(p, err)
	}
	// Build next to dst and rename, so a failed copy never leaves a
	// half-built plugin where a launch would load it.
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".tmp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, s := range list {
		if err := copyTree(filepath.Join(dir, s.Rel), filepath.Join(tmp, "skills", s.Name)); err != nil {
			return unavailable(p, err)
		}
	}
	manifest, _ := json.MarshalIndent(map[string]string{
		"name":        PackName,
		"version":     "0.0.1",
		"description": fmt.Sprintf("The %s role's skills from skills pack %s, built by agent-kernel", role, Short(p.Version())),
	}, "", "  ")
	if err := os.MkdirAll(filepath.Join(tmp, ".claude-plugin"), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmp, ".claude-plugin", "plugin.json"), append(manifest, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// copyTree copies the dir src to dst, refusing any entry that is not a dir
// or a regular file. Files keep their execute bit.
func copyTree(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	switch {
	case info.IsDir():
		if err := os.MkdirAll(dst, 0o700); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyTree(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		return nil
	case info.Mode().IsRegular():
		b, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		mode := os.FileMode(0o600)
		if info.Mode()&0o111 != 0 {
			mode = 0o700
		}
		return os.WriteFile(dst, b, mode)
	case info.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("%s is a symlink", src)
	}
	return fmt.Errorf("%s is not a regular file", src)
}
