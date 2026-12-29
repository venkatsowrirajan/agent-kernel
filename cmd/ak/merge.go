package main

import (
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

const mergeUsage = `usage: ak merge COMMAND [flags] [args]

  list [-repo NAME]         each repo's merge grant, whether merges are paused,
                            and the kernel's merge records, newest first
  show ID                   one merge record, with the gates it checked
  pause                     hold every repo's merges until ak merge resume
  resume                    end a pause

The kernel doesn't merge yet: these commands set and read the approval the
gated merge (issue 205) will act on. ak repo merge sets a repo's grant.
A grant says how PRs merge while the captain is away. It is not a security
boundary: a worker can still write ak.db or run gh pr merge.
`

// repoMergeUsage is ak repo merge's part of repoUsage.
const repoMergeUsage = `  merge -name NAME [-mode off|shadow|on] [-note TEXT]
                            set the repo's merge grant, or with no -mode print
                            its history; you or your captain session set it,
                            a worker run (AK_TOKEN set) can't
`

// refuseWorker refuses a command that changes what the kernel may merge in
// a worker run. The user, or their captain session acting for them, sets a
// grant through this CLI. The captain has no MCP tool for it, and a
// worker's ak carries AK_TOKEN.
func refuseWorker(cmd string) error {
	if os.Getenv("AK_TOKEN") == "" {
		return nil
	}
	return fmt.Errorf("%s changes what the kernel may merge, which the user or their captain session sets, and "+
		"this is a worker run (AK_TOKEN is set). Workers can't set it", cmd)
}

func repoMerge(args []string) error {
	fs := flag.NewFlagSet("repo merge", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, repoUsage) }
	name := fs.String("name", "", "the repo's registry name (ak repo list)")
	mode := fs.String("mode", "", "off, shadow (record what it would merge, make no call) or on")
	note := fs.String("note", "", "why, kept with the grant")
	fs.Parse(args)
	if *name == "" || fs.NArg() > 0 {
		fmt.Fprint(os.Stderr, repoUsage)
		return errors.New("ak repo merge needs -name and no other arguments")
	}
	if *mode != "" {
		if err := refuseWorker("ak repo merge -mode"); err != nil {
			return err
		}
		if !store.ValidMergeMode(*mode) {
			return fmt.Errorf("-mode %q: want off, shadow or on", *mode)
		}
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	r, err := namedRepo(s, *name)
	if err != nil {
		return err
	}
	if *mode == "" {
		h, err := store.GrantHistory(s.DB, r.Name)
		if err != nil {
			return err
		}
		if len(h) == 0 {
			fmt.Printf("%s has no merge grant, so merging is off.\n", r.Name)
			return nil
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		for _, g := range h {
			fmt.Fprintf(w, "grant %d\t%s\t%s\t%s\n", g.ID, stamp(g.At), grantMode(g), g.Note)
		}
		return w.Flush()
	}
	g := &store.MergeGrant{Repo: r.Name, Origin: store.RepoKey(r), Mode: *mode, SetBy: "cli", Note: *note, At: now()}
	if err := s.Tx(func(tx *sql.Tx) error { return store.AddGrant(tx, g) }); err != nil {
		return err
	}
	fmt.Printf("merging is %s for %s (grant %d). The kernel doesn't merge yet, so nothing changes until it does.\n",
		g.Mode, r.Name, g.ID)
	return nil
}

// namedRepo is the registered repo called name.
func namedRepo(s *store.Store, name string) (*store.Repo, error) {
	r, err := store.GetRepo(s.DB, name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("no repo named %q; ak repo list shows the registered repos", name)
	}
	return r, err
}

// grantMode says what the kernel reads from g.
func grantMode(g store.MergeGrant) string {
	switch {
	case !g.Audited:
		return g.Mode + ", but no audit row matches this grant, so the kernel reads it as off"
	case !g.Current:
		return g.Mode + ", but the repo under this name was registered after it or is another checkout, so the kernel reads it as off"
	}
	return g.Mode
}

func stamp(at int64) string { return time.Unix(at, 0).Format("2006-01-02 15:04") }

func mergeCmd(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, mergeUsage)
		return errors.New("ak merge needs a command")
	}
	sub, args := args[0], args[1:]
	if sub == "-h" || sub == "-help" || sub == "--help" || sub == "help" {
		fmt.Print(mergeUsage)
		return nil
	}
	fs := flag.NewFlagSet("merge "+sub, flag.ExitOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, mergeUsage) }
	repo := new(string)
	if sub == "list" {
		repo = fs.String("repo", "", "only this repo's grant and records")
	}
	fs.Parse(args)
	want := map[string]int{"list": 0, "show": 1, "pause": 0, "resume": 0}
	if n, ok := want[sub]; !ok || fs.NArg() != n {
		fmt.Fprint(os.Stderr, mergeUsage)
		return fmt.Errorf("bad ak merge command: %s", strings.Join(append([]string{sub}, args...), " "))
	}
	if sub == "resume" {
		// A pause is safe from anyone. Ending one is for the user or their captain
		// session, never a worker run.
		if err := refuseWorker("ak merge resume"); err != nil {
			return err
		}
	}
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	switch sub {
	case "pause":
		if err := s.Tx(func(tx *sql.Tx) error { return store.PauseMerges(tx, now(), "cli") }); err != nil {
			return err
		}
		fmt.Println("merges are paused in every repo until ak merge resume.")
	case "resume":
		if err := s.Tx(func(tx *sql.Tx) error { return store.ResumeMerges(tx, now(), "cli") }); err != nil {
			return err
		}
		fmt.Println("merges aren't paused; each repo's grant decides.")
	case "show":
		id, err := strconv.ParseInt(fs.Arg(0), 10, 64)
		if err != nil {
			return fmt.Errorf("ak merge show takes a record id, got %q", fs.Arg(0))
		}
		m, err := store.MergeByID(s.DB, id)
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("no merge record %d; ak merge list shows them", id)
		} else if err != nil {
			return err
		}
		showMerge(m)
	case "list":
		return listMerges(s, *repo)
	}
	return nil
}

func listMerges(s *store.Store, repo string) error {
	key := ""
	if repo != "" {
		r, err := namedRepo(s, repo)
		if err != nil {
			return err
		}
		key = store.RepoKey(r)
	}
	if since, paused, err := store.MergesPaused(s.DB); err != nil {
		return err
	} else if paused {
		fmt.Printf("merges are paused in every repo since %s; ak merge resume ends it.\n", stamp(since))
	}
	gs, err := store.LatestGrants(s.DB)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "grants:")
	n := 0
	for _, g := range gs {
		if repo != "" && g.Repo != repo {
			continue
		}
		n++
		fmt.Fprintf(w, "  %s\t%s\tgrant %d, %s, from %s\n", g.Repo, grantMode(g), g.ID, stamp(g.At), g.SetBy)
	}
	if n == 0 {
		fmt.Fprintln(w, "  none, so merging is off everywhere")
	}
	ms, err := store.ListMerges(s.DB, key, 50)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "merges:")
	if len(ms) == 0 {
		fmt.Fprintln(w, "  none")
	}
	for _, m := range ms {
		fmt.Fprintf(w, "  %d\t%s\t%s\t%s\t%s\n", m.ID, m.State, short(m.Head), m.PRURL, stamp(m.CreatedAt))
	}
	return w.Flush()
}

func showMerge(m store.Merge) {
	w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	row := func(k, v string) {
		if v != "" {
			fmt.Fprintf(w, "%s\t%s\n", k, v)
		}
	}
	row("merge", strconv.FormatInt(m.ID, 10))
	row("state", m.State)
	row("lane", m.LaneID)
	row("pr", m.PRURL)
	row("head", m.Head)
	row("base", strings.TrimSpace(m.BaseBranch+" "+m.BaseSHA))
	row("merge commit", m.MergeSHA)
	row("method", m.Method)
	row("grant", strconv.FormatInt(m.GrantID, 10))
	row("held by", m.Gate)
	row("detail", m.Detail)
	row("at", stamp(m.CreatedAt))
	if m.EndedAt > 0 {
		row("ended", stamp(m.EndedAt))
	}
	row("gates", m.Gates)
	w.Flush()
}
