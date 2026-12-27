package contain

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
)

// ReasonFile is the file in a run dir that ak contain writes the cap to
// when the run hits it.
const ReasonFile = "proc-cap"

// CapExit is the exit status of ak contain when its command hit the cap.
const CapExit = 125

// Main is ak contain: it runs a command in a user namespace of its own,
// capped at -cap tasks, and passes on its exit status. At the cap it
// writes the cap to the -reason file, says so on stderr, kills the whole
// namespace and exits CapExit. When the command exits, anything it left
// running is killed. Where containment isn't available it says so and runs
// the command uncontained.
func Main(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("contain", flag.ContinueOnError)
	fs.SetOutput(stderr)
	limit := fs.Int("cap", DefaultCap, "tasks (threads included) the command may have at once; 0 for no cap")
	reason := fs.String("reason", "", "file to write the cap to when the command hits it")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	argv := fs.Args()
	if len(argv) == 0 || *limit < 0 {
		fmt.Fprintln(stderr, "usage: ak contain [-cap N] [-reason FILE] -- CMD [ARG]...")
		return 2
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		fmt.Fprintf(stderr, "ak contain: %v\n", err)
		return 127
	}
	if *limit > 0 {
		if err := Available(); err != nil {
			fmt.Fprintf(stderr, "ak contain: process containment is unavailable, so this runs with no process cap: %v\n", err)
			*limit = 0
		}
	}
	if *limit == 0 {
		err := syscall.Exec(path, argv, os.Environ())
		fmt.Fprintf(stderr, "ak contain: %v\n", err)
		return 126
	}
	cmd := exec.Command(path, argv[1:]...)
	cmd.Args[0] = argv[0]
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	// The terminal sends its own SIGINT and SIGQUIT to the command, which
	// shares this process group, so they are caught and dropped here.
	// Ignoring them instead would pass the ignore on through exec to the
	// whole session. Hangups and terms are passed on.
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGHUP, syscall.SIGTERM)
	box, err := Wrap(cmd, *limit)
	if err == nil {
		if err = cmd.Start(); err != nil {
			box.Close()
		} else {
			err = box.Release()
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "ak contain: %v\n", err)
		return 126
	}
	go func() {
		for s := range sigs {
			if s == syscall.SIGHUP || s == syscall.SIGTERM {
				cmd.Process.Signal(s)
			}
		}
	}()
	capHit, werr := box.Wait(func() {
		if *reason != "" {
			os.WriteFile(*reason, []byte(fmt.Sprintf("%d\n", box.Cap)), 0o600)
		}
		fmt.Fprintf(stderr, "\nak contain: %s\n", CapMessage(box.Cap))
		cmd.Process.Kill()
	})
	var ee *exec.ExitError
	switch {
	case capHit:
		return CapExit
	case werr == nil:
		return 0
	case errors.As(werr, &ee):
		if st, ok := ee.Sys().(syscall.WaitStatus); ok && st.Signaled() {
			return 128 + int(st.Signal())
		}
		return ee.ExitCode()
	}
	return 1
}

// ReadReason is the cap a run hit, from the -reason file ak contain wrote,
// or 0 if it hit none.
func ReadReason(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}
