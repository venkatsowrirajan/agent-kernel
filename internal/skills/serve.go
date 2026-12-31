package skills

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// MaxServeFile caps the size of a file ServeFile returns.
const MaxServeFile = 256 << 10

// ServedSkill is a skill ServeList lists: its name and its description.
type ServedSkill struct {
	Name        string
	Description string
	rel         string
}

// ServeList lists the skills that roles carry in p's clone under home,
// sorted by name, each once. It reads only the pack at PackRoot(home, p) in
// the clone, never a worktree, so a worker can't plant a skill the captain then loads. The
// caller checks the clone (Check) before it serves from it. Each skill is
// held to a role build's rules: a SKILL.md with a name and a description,
// names in [a-z0-9-], no symlinks, and only dirs and regular files.
func ServeList(home string, p Pin, roles []string) ([]ServedSkill, error) {
	list, err := served(home, p, roles)
	if err != nil {
		return nil, err
	}
	dir := PackRoot(home, p)
	for i, s := range list {
		desc, err := checkSkill(dir, s)
		if err != nil {
			return nil, unavailable(p, err)
		}
		list[i].Description = desc
	}
	return list, nil
}

// checkSkill holds s to a role build's rules: a SKILL.md with a name and a
// description, and only dirs and regular files under its dir. It returns
// the description.
func checkSkill(dir string, s ServedSkill) (string, error) {
	_, desc, err := ReadSkill(dir, Skill{s.Name, s.rel})
	if err != nil {
		return "", err
	}
	return desc, plainTree(dir, s.rel)
}

// ServeFile returns the file at path in skill's dir in p's clone under home,
// or its SKILL.md when path is empty. The skill must be one roles carry, and
// it is held to the same rules as in ServeList. path is slash-separated and
// relative to the skill's dir, and may not climb out of it. Every element of
// the path is checked with Lstat, so a symlink anywhere on it is refused, and
// the file must be a regular file of at most MaxServeFile bytes. The mode is
// checked before the file is opened, since opening a FIFO blocks.
func ServeFile(home string, p Pin, roles []string, skill, path string) ([]byte, error) {
	path, err := cleanPath(skill, path)
	if err != nil {
		return nil, err
	}
	list, err := served(home, p, roles)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(list, func(s ServedSkill) bool { return s.Name == skill })
	if i < 0 {
		return nil, fmt.Errorf("skill %s isn't in role %s", skill, strings.Join(roles, " or "))
	}
	dir := PackRoot(home, p)
	if _, err := checkSkill(dir, list[i]); err != nil {
		return nil, unavailable(p, err)
	}
	rel := filepath.Join(list[i].rel, filepath.FromSlash(path))
	return readPlain(dir, rel, filepath.ToSlash(rel))
}

// cleanPath checks path, a file in skill's dir, and returns it, or SKILL.md
// for "". It is slash-separated, relative to the dir, and may not climb out.
func cleanPath(skill, path string) (string, error) {
	switch {
	case path == "":
		return "SKILL.md", nil
	case strings.HasPrefix(path, "/") || filepath.IsAbs(path):
		return "", fmt.Errorf("path %q is absolute: give it relative to skill %s's dir", path, skill)
	case slices.Contains(strings.Split(path, "/"), ".."):
		return "", fmt.Errorf("path %q climbs out of skill %s", path, skill)
	case !fs.ValidPath(path) || path == ".":
		return "", fmt.Errorf("path %q isn't a clean path in skill %s", path, skill)
	}
	return path, nil
}

// readPlain reads the file at rel under dir, named shown in errors. A
// symlink anywhere on rel is refused, and the file must be a regular file of
// at most MaxServeFile bytes. The mode is checked before the file is
// opened, since opening a FIFO blocks.
func readPlain(dir, rel, shown string) ([]byte, error) {
	if err := noLinks(dir, rel); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s does not exist", shown)
	} else if err != nil {
		return nil, err
	}
	full := filepath.Join(dir, rel)
	info, err := os.Lstat(full)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", shown)
	}
	if info.Size() > MaxServeFile {
		return nil, fmt.Errorf("%s is over the %d byte cap", shown, MaxServeFile)
	}
	f, err := os.Open(full)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil {
		return nil, err
	} else if !os.SameFile(info, opened) {
		return nil, fmt.Errorf("%s changed while it was read", shown)
	}
	// Read one byte past the cap, so a file that grew since Lstat is refused too.
	b, err := io.ReadAll(io.LimitReader(f, MaxServeFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxServeFile {
		return nil, fmt.Errorf("%s is over the %d byte cap", shown, MaxServeFile)
	}
	return b, nil
}

// served gathers the skills of roles, sorted by name. A skill two roles
// carry keeps the dir of the first role that names it.
func served(home string, p Pin, roles []string) ([]ServedSkill, error) {
	if len(roles) == 0 {
		return nil, errors.New("name at least one role")
	}
	dir, err := checkedPackRoot(Dir(home, p), p)
	if err != nil {
		return nil, unavailable(p, err)
	}
	var out []ServedSkill
	for _, role := range roles {
		list, err := RoleSkills(dir, role)
		if err != nil {
			return nil, unavailable(p, err)
		}
		for _, s := range list {
			if !slices.ContainsFunc(out, func(o ServedSkill) bool { return o.Name == s.Name }) {
				out = append(out, ServedSkill{Name: s.Name, rel: s.Rel})
			}
		}
	}
	slices.SortFunc(out, func(a, b ServedSkill) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}
