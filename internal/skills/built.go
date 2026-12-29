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

// A harness that can't load a plugin (agy) gets its run's built plugin from
// the kernel's worker skill tool. These read that plugin, and only the
// skills in it, so the tool serves the run's own role and nothing else.

// MaxBuiltFile caps the size of a file BuiltFile returns.
const MaxBuiltFile = 256 << 10

// BuiltSkill is a skill in a built plugin: its name and its description.
type BuiltSkill struct {
	Name, Description string
}

// BuiltSkills lists the skills in the built plugin at dir, sorted by name.
func BuiltSkills(dir string) ([]BuiltSkill, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "skills"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("this run has no skills pack")
	} else if err != nil {
		return nil, err
	}
	var out []BuiltSkill
	for _, e := range entries {
		if !e.IsDir() || !ValidName(e.Name()) {
			continue
		}
		_, desc, err := ReadSkill(dir, Skill{Name: e.Name(), Rel: filepath.Join("skills", e.Name())})
		if err != nil {
			return nil, err
		}
		out = append(out, BuiltSkill{Name: e.Name(), Description: desc})
	}
	slices.SortFunc(out, func(a, b BuiltSkill) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// BuiltFile returns the file at path in skill's dir of the built plugin at
// dir, or its SKILL.md when path is empty. path is slash-separated and
// relative to the skill's dir, and may not climb out of it. A symlink
// anywhere on the path is refused, and the file must be a regular file of at
// most MaxBuiltFile bytes. The mode is checked before the file is opened,
// since opening a FIFO blocks.
func BuiltFile(dir, skill, path string) ([]byte, error) {
	list, err := BuiltSkills(dir)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(list, func(s BuiltSkill) bool { return s.Name == skill }) {
		names := make([]string, len(list))
		for i, s := range list {
			names[i] = s.Name
		}
		return nil, fmt.Errorf("no skill %s in this run's skills pack; it has %s", skill, strings.Join(names, ", "))
	}
	if path == "" {
		path = "SKILL.md"
	}
	switch {
	case strings.HasPrefix(path, "/") || filepath.IsAbs(path):
		return nil, fmt.Errorf("path %q is absolute: give it relative to skill %s's dir", path, skill)
	case slices.Contains(strings.Split(path, "/"), ".."):
		return nil, fmt.Errorf("path %q climbs out of skill %s", path, skill)
	case !fs.ValidPath(path) || path == ".":
		return nil, fmt.Errorf("path %q isn't a clean path in skill %s", path, skill)
	}
	rel := filepath.Join("skills", skill, filepath.FromSlash(path))
	shown := skill + "/" + path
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
	if info.Size() > MaxBuiltFile {
		return nil, fmt.Errorf("%s is over the %d byte cap", shown, MaxBuiltFile)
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
	// One byte past the cap, so a file that grew since Lstat is refused too.
	b, err := io.ReadAll(io.LimitReader(f, MaxBuiltFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxBuiltFile {
		return nil, fmt.Errorf("%s is over the %d byte cap", shown, MaxBuiltFile)
	}
	return b, nil
}
