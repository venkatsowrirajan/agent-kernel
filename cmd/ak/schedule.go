package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
)

const scheduleUsage = `usage: ak schedule COMMAND [args]

  list [-all]     list schedules: id, name, state, when, zone, next run in
                  the schedule's zone and last lane; -all adds removed ones
  pause ID        stop opening lanes until resumed
  resume ID       start again at the first slot after now, with no
                  catch-up for slots missed while paused
  remove ID       end the schedule; list -all still shows it

ak submit -every or -at makes a schedule. Each slot opens one lane with the
task, and skips while the schedule's last lane is still open.
`

func scheduleCmd(args []string) error {
	if len(args) == 0 {
		return errors.New(strings.TrimSpace(scheduleUsage))
	}
	sub := args[0]
	if sub == "-h" || sub == "--help" || sub == "help" {
		fmt.Print(scheduleUsage)
		return nil
	}
	fs := flag.NewFlagSet("schedule "+sub, flag.ContinueOnError)
	all := false
	switch sub {
	case "list":
		fs.BoolVar(&all, "all", false, "include removed schedules")
	case "pause", "resume", "remove":
	default:
		return fmt.Errorf("unknown schedule command %q\n\n%s", sub, scheduleUsage)
	}
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	var id int64
	if sub == "list" {
		if fs.NArg() != 0 {
			return errors.New("usage: ak schedule list [-all]")
		}
	} else {
		if os.Getenv("AK_TOKEN") != "" {
			return errors.New("schedules change at the user's word, and this is a worker run (AK_TOKEN is set)")
		}
		var err error
		if fs.NArg() != 1 {
			return fmt.Errorf("usage: ak schedule %s ID", sub)
		}
		if id, err = strconv.ParseInt(fs.Arg(0), 10, 64); err != nil || id <= 0 {
			return errors.New("schedule id must be a positive integer")
		}
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	svc := &captain.Service{S: s, Home: home(), CLI: true}
	var out string
	if sub == "list" {
		out, err = svc.ListSchedules(all)
	} else {
		out, err = svc.SetSchedule(id, sub)
	}
	if err != nil {
		return err
	}
	fmt.Println(out)
	return nil
}
