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
// sorted by name, each once. It reads only the clone at Dir(home, p), never
// a worktree, so a worker can't plant a skill the captain then loads. The
// caller checks the clone (Check) before it serves from it. Each skill is
// held to a role build's rules: a SKILL.md with a name and a description,
// names in [a-z0-9-], no symlinks, and only dirs and regular files.
func ServeList(home string, p Pin, roles []string) ([]ServedSkill, error) {
	list, err := served(home, p, roles)
	if err != nil {
		return nil, err
	}
	dir := Dir(home, p)
	for i, s := range list {
		_, desc, err := ReadSkill(dir, Skill{s.Name, s.rel})
		if err == nil {
			err = plainTree(dir, s.rel)
		}
		if err != nil {
			return nil, unavailable(p, err)
		}
		list[i].Description = desc
	}
	return list, nil
}

// ServeFile returns the file at path in skill's dir in p's clone under home,
// or its SKILL.md when path is empty. The skill must be one roles carry. path
// is slash-separated and relative to the skill's dir, and may not climb out
// of it. Every element of the path is checked with Lstat, so a symlink
// anywhere on it is refused, and the file must be a regular file of at most
// MaxServeFile bytes.
func ServeFile(home string, p Pin, roles []string, skill, path string) ([]byte, error) {
	if path == "" {
		path = "SKILL.md"
	}
	if strings.HasPrefix(path, "/") || filepath.IsAbs(path) {
		return nil, fmt.Errorf("path %q is absolute: give it relative to skill %s's dir", path, skill)
	}
	if slices.Contains(strings.Split(path, "/"), "..") {
		return nil, fmt.Errorf("path %q climbs out of skill %s", path, skill)
	}
	if !fs.ValidPath(path) || path == "." {
		return nil, fmt.Errorf("path %q isn't a clean path in skill %s", path, skill)
	}
	list, err := served(home, p, roles)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(list, func(s ServedSkill) bool { return s.Name == skill })
	if i < 0 {
		return nil, fmt.Errorf("skill %s isn't in role %s", skill, strings.Join(roles, " or "))
	}
	dir := Dir(home, p)
	rel := filepath.Join(list[i].rel, filepath.FromSlash(path))
	shown := filepath.ToSlash(rel)
	if err := noLinks(dir, rel); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s does not exist", shown)
	} else if err != nil {
		return nil, err
	}
	f, err := os.Open(filepath.Join(dir, rel))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", shown)
	}
	// Read one byte past the cap, so a file that grew since Stat is refused too.
	b, err := io.ReadAll(io.LimitReader(f, MaxServeFile+1))
	if err != nil {
		return nil, err
	}
	if info.Size() > MaxServeFile || len(b) > MaxServeFile {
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
	dir := Dir(home, p)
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
