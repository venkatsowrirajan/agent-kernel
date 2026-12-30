package skills

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A harness that can't load a plugin (agy) gets its run's built plugin from
// the kernel's worker skill tool. These read that plugin, and only the
// skills in it, so the tool serves the run's own role and nothing else.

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
// relative to the skill's dir, and is held to ServeFile's rules.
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
	path, err = cleanPath(skill, path)
	if err != nil {
		return nil, err
	}
	return readPlain(dir, filepath.Join("skills", skill, filepath.FromSlash(path)), skill+"/"+path)
}
