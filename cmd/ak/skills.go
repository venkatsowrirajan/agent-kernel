package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

const skillsUsage = "usage: ak skills pin [-repo URL] [-path DIR] TAG | ak skills show | ak skills next SKILL [OUTCOME] | ak skills unpin | ak skills contract [-json]"

func skillsCmd(args []string) error {
	if len(args) == 0 {
		return errors.New(skillsUsage)
	}
	if args[0] == "contract" {
		// It reads no store, so pack tooling can run it anywhere.
		fs := flag.NewFlagSet("skills contract", flag.ExitOnError)
		asJSON := fs.Bool("json", false, "print the contract as JSON, with its JSON Schemas")
		fs.Parse(args[1:])
		if fs.NArg() > 0 {
			return errors.New("usage: ak skills contract [-json]")
		}
		return skillsContract(os.Stdout, *asJSON)
	}
	fs := flag.NewFlagSet("skills "+args[0], flag.ExitOnError)
	repo := fs.String("repo", "", "the skills repo's git URL (default "+skills.DefaultRepo+")")
	path := fs.String("path", "", "the pack's dir in the repo, such as apps/factory (default the repo's root)")
	sub, rest := args[0], args[1:]
	// The tag may come before or after the flags.
	var tag string
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		tag, rest = rest[0], rest[1:]
	}
	fs.Parse(rest)
	if tag == "" && fs.NArg() > 0 {
		tag, rest = fs.Arg(0), fs.Args()[1:]
	} else {
		rest = fs.Args()
	}
	switch {
	case sub == "show" && tag == "" && *repo == "" && *path == "":
	case sub == "next" && tag != "" && *repo == "" && *path == "" && len(rest) <= 1:
	case (sub == "pin" && tag != "" || sub == "unpin" && tag == "" && *repo == "" && *path == "") && len(rest) == 0:
		if os.Getenv("AK_TOKEN") != "" {
			return errors.New("ak skills " + sub + " changes the skills every new worker loads, at the user's word, " +
				"and this is a worker run (AK_TOKEN is set)")
		}
	default:
		return errors.New(skillsUsage)
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	c := &captain.Service{S: s, Home: home()}
	var text string
	switch sub {
	case "unpin":
		text, err = c.UnpinSkills()
	case "next":
		text, err = c.SkillsNext(tag, strings.Join(rest, ""))
	default:
		text, err = c.PinSkills(tag, *repo, *path)
	}
	if err != nil {
		return err
	}
	fmt.Print(captain.ForCLI(text))
	return nil
}

// runPack is the built plugin in runDir, as the skill tool serves it.
func runPack(runDir string) worker.Pack {
	dir := filepath.Join(runDir, skills.PackDir)
	return worker.Pack{
		Dir: dir,
		List: func() ([]worker.SkillInfo, error) {
			list, err := skills.BuiltSkills(dir)
			out := make([]worker.SkillInfo, len(list))
			for i, s := range list {
				out[i] = worker.SkillInfo{Name: s.Name, Description: s.Description}
			}
			return out, err
		},
		File: func(skill, path string) ([]byte, error) { return skills.BuiltFile(dir, skill, path) },
	}
}
