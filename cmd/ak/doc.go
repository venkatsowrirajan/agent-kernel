package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
)

const docUsage = `usage: ak doc COMMAND [flags] [args]

  add -file PATH [-lane LANE]
                            register a decision doc for the user to answer on
                            the dashboard; the kernel copies its text in
  list                      list open docs
  show ID                   show the user's answers, without marking them read
  close ID                  close a doc; its card leaves the dashboard
`

func docCmd(args []string) error {
	if len(args) == 0 {
		return errors.New(docUsage)
	}
	sub := args[0]
	fs := flag.NewFlagSet("doc "+sub, flag.ContinueOnError)
	file := fs.String("file", "", "the doc's markdown file")
	lane := fs.String("lane", "", "the report lane that wrote it")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	want := 1
	switch sub {
	case "add":
		want = 0
		if *file == "" {
			return errors.New(docUsage)
		}
	case "list":
		want = 0
	case "show", "close":
	case "-h", "--help", "help":
		fmt.Print(docUsage)
		return nil
	default:
		return fmt.Errorf("unknown doc command %q\n\n%s", sub, docUsage)
	}
	if fs.NArg() != want || sub != "add" && (*file != "" || *lane != "") {
		return errors.New(docUsage)
	}
	if (sub == "add" || sub == "close") && os.Getenv("AK_TOKEN") != "" {
		return errors.New("only the captain registers and closes docs; a worker cannot (AK_TOKEN is set)")
	}
	var id int64
	if want == 1 {
		var err error
		if id, err = strconv.ParseInt(fs.Arg(0), 10, 64); err != nil || id <= 0 {
			return fmt.Errorf("%q is not a doc id", fs.Arg(0))
		}
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	svc := &captain.Service{S: s, Home: home()}
	var out string
	switch sub {
	case "add":
		out, err = svc.RegisterDoc(*file, *lane)
	case "list":
		out, err = svc.ListDocs()
	case "show":
		out, err = svc.DocAnswers(id, true)
	case "close":
		out, err = svc.CloseDoc(id)
	}
	if err != nil {
		return err
	}
	fmt.Println(out)
	return nil
}
