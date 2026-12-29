package main

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/dash"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// dashCmd runs the dashboard as a headless service, one per home, in its
// own detached process: never a child of the caller's session, so it
// outlives a captain restart. Plain ak dash starts it if none serves and
// prints a fresh login address. stop, restart, status and login manage the
// running one, and -foreground serves in this process, for debugging.
//
// The serving dash never takes the leader lock or ticks. It writes ak.db
// only for a Memory tab action, in one transaction per action, to queue
// a lane action through supervisor.SendDash, to queue a new task through
// captain.Service.SubmitDash, and to set the mode through
// captain.Service.SetModeBrief.
func dashCmd(args []string) error {
	if os.Getenv("AK_TOKEN") != "" {
		return errors.New("ak dash is the user's own view of the kernel, and this is a worker run (AK_TOKEN is set). " +
			"Report through the worker tools instead")
	}
	sub := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	if sub == "" && (slices.Contains(args, "-foreground") || slices.Contains(args, "--foreground")) {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runDash(ctx, args, launch, os.Stdout)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	bin, _ := newSupervisorBin(home(), resolveBin(self))
	return dashControl(sub, args, captain.DashStarter{Home: home(), Bin: bin}, launch, os.Stdout)
}

// defaultDashAddr is where a dash serves when no -addr is given: a fixed
// port, so the dashboard's address stays the same across restarts.
const defaultDashAddr = "127.0.0.1:43781"

// dashAddr is the address runDash tries first when no -addr is given:
// $AK_DASH_ADDR if set, else defaultDashAddr. Tests set it to a port of
// their own, so the ak they build never binds the user's.
func dashAddr() string { return cmp.Or(os.Getenv("AK_DASH_ADDR"), defaultDashAddr) }

// dashStopGrace is how long ak dash stop waits after SIGTERM before SIGKILL.
var dashStopGrace = 5 * time.Second

// dashControl is ak dash without -foreground: sub is "", stop, restart,
// status or login, run against the dash d starts.
func dashControl(sub string, args []string, d captain.DashStarter, launch func([]string) error, out io.Writer) error {
	fs := flag.NewFlagSet("dash "+sub, flag.ContinueOnError)
	var addr *string
	if sub == "" || sub == "restart" {
		addr = fs.String("addr", "", "loopback address to serve on, for a dash this starts "+
			"(default: the address the running one has, else "+defaultDashAddr+", or a free port if that one is taken)")
	}
	var open *bool
	if sub != "stop" && sub != "status" {
		open = fs.Bool("open", false, "open the dashboard in your browser instead of printing its address")
	}
	if sub == "" {
		fs.Bool("foreground", false, "serve in this process until interrupted, for debugging")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("ak dash %s takes no arguments, got %q", sub, fs.Args())
	}
	r, err := d.Running()
	if err != nil {
		return err
	}
	switch sub {
	case "status":
		if r.PID == 0 {
			fmt.Fprintln(out, "ak dash: not serving; `ak dash` starts it")
			return nil
		}
		fmt.Fprintf(out, "ak dash: serving on %s (pid %d); its log is %s\n", orUnknown(r.Addr), r.PID, d.LogPath())
		return nil
	case "stop":
		pid, err := d.Stop(dashStopGrace)
		if err != nil {
			return err
		}
		if pid == 0 {
			fmt.Fprintln(out, "ak dash: not serving")
		} else {
			fmt.Fprintf(out, "ak dash: stopped pid %d\n", pid)
		}
		return nil
	case "restart":
		if *addr == "" {
			*addr = r.Addr
		}
		if pid, err := d.Stop(dashStopGrace); err != nil {
			return err
		} else if pid != 0 {
			fmt.Fprintf(out, "ak dash: stopped pid %d\n", pid)
		}
		r = captain.Dash{}
	case "", "login":
	default:
		return fmt.Errorf("ak dash: unknown command %q (want stop, restart, status or login)", sub)
	}
	if r.PID == 0 {
		if sub == "login" {
			return errors.New("ak dash: not serving; `ak dash` starts it and prints a login address")
		}
		if *addr != "" {
			d.Args = []string{"-addr", *addr}
		}
		if s := d.Ensure(); s.Status == captain.StepYou {
			return fmt.Errorf("ak dash: %s; %s", s.Detail, s.Fix)
		}
		if r, err = d.Running(); err != nil {
			return err
		}
		fmt.Fprintf(out, "ak dash: started on %s (pid %d), in its own process; `ak dash stop` stops it\n", orUnknown(r.Addr), r.PID)
		if def := dashAddr(); *addr == "" && r.Addr != "" && r.Addr != def && !strings.HasSuffix(def, ":0") {
			fmt.Fprintf(out, "ak dash: %s was taken, so it serves on a free port instead\n", def)
		}
	} else if sub == "" && *addr != "" && *addr != r.Addr {
		fmt.Fprintf(out, "ak dash: already serving on %s (pid %d); `ak dash restart -addr %s` moves it\n", orUnknown(r.Addr), r.PID, *addr)
	}
	url, err := d.Login(10 * time.Second)
	if err != nil {
		return fmt.Errorf("ak dash: %w", err)
	}
	if *open {
		// The redirect page outlives this process; a later -open sweeps it.
		_, err := openBrowser(d.Home, url, launch)
		if err == nil {
			fmt.Fprintf(out, "ak dash: opened the dashboard in your browser; it serves on %s\n", orUnknown(r.Addr))
			return nil
		}
		fmt.Fprintf(out, "ak dash: %v\n", err)
	}
	fmt.Fprintf(out, "ak dash: open %s (good once, for %s)\n", url, dash.TokenTTL)
	return nil
}

// listenDash listens on addr, or with none given on dashAddr(), falling back
// to a free port when something else holds that one (another user's dash
// on a shared host, say). An explicit addr has no fallback.
func listenDash(addr string, out io.Writer) (net.Listener, error) {
	if addr != "" {
		return dash.Listen(addr)
	}
	def := dashAddr()
	ln, err := dash.Listen(def)
	if err == nil {
		return ln, nil
	}
	fmt.Fprintf(out, "ak dash: can't serve on %s (%v), so serving on a free port instead\n", def, err)
	return dash.Listen("127.0.0.1:0")
}

func orUnknown(addr string) string {
	if addr == "" {
		return "an unknown address"
	}
	return addr
}

// runDash serves the dashboard in this process until ctx ends: ak dash
// -foreground, and the detached dash DashStarter starts. The browser
// launcher and output are passed in for tests.
func runDash(ctx context.Context, args []string, launch func([]string) error, out io.Writer) error {
	fs := flag.NewFlagSet("dash", flag.ContinueOnError)
	addr := fs.String("addr", "", "loopback address to serve on (default "+defaultDashAddr+
		", or a free port if that one is taken; port 0 picks a free one)")
	open := fs.Bool("open", false, "open the dashboard in your browser")
	fs.Bool("foreground", true, "serve in this process (always, here)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("dash takes no arguments, got %q", fs.Args())
	}
	h := home()
	ln, err := listenDash(*addr, out)
	if err != nil {
		return err
	}
	defer ln.Close()
	var opener atomic.Pointer[dash.Opener] // set once the server already serves
	defer func() {
		if o := opener.Load(); o != nil {
			o.Remove() // Ctrl-C or SIGTERM before anyone logged in
		}
	}()
	srv, err := dash.New(dash.Config{
		Leader: func() bool { return captain.Leader(h) != nil },
		DB:     supervisor.DBPath(h),
		Write:  func(f func(tx *sql.Tx) error) error { return dashWrite(supervisor.DBPath(h), f) },
		Send: func(now int64, kind, laneID, nonce string, c supervisor.Command) (int64, bool, error) {
			return dashSend(supervisor.DBPath(h), now, kind, laneID, nonce, c)
		},
		Submit: func(nonce string, c supervisor.Command) (string, int64, error) {
			return dashSubmit(h, nonce, c)
		},
		SetMode: func(mode, words, back, ws string) (*captain.Brief, error) {
			return dashSetMode(h, mode, words, back, ws)
		},
		OnLogin: func() {
			if o := opener.Load(); o != nil {
				o.Remove()
			}
		},
	}, ln.Addr().(*net.TCPAddr))
	if err != nil {
		return err
	}

	// Wait for Run on the way out, so its read handle closes before
	// runDash returns.
	rctx, stopRun := context.WithCancel(ctx)
	ran := make(chan struct{})
	go func() { srv.Run(rctx); close(ran) }()
	defer func() { stopRun(); <-ran }()
	hs := &http.Server{Handler: srv, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute,
		MaxHeaderBytes: 64 << 10, BaseContext: func(_ net.Listener) context.Context { return ctx }}
	served := make(chan error, 1)
	go func() { served <- hs.Serve(ln) }()

	// Answer ak dash login: catch SIGUSR1 before saying this process
	// answers it, since an uncaught one kills it.
	usr1 := make(chan os.Signal, 1)
	signal.Notify(usr1, syscall.SIGUSR1)
	defer signal.Stop(usr1)
	unrecord, err := captain.RecordServing(h, ln.Addr().String())
	if err != nil {
		return err
	}
	defer unrecord()
	go func() {
		for {
			select {
			case <-usr1:
				if err := captain.AnswerLogins(h, srv.NewLogin); err != nil {
					fmt.Fprintf(out, "ak dash: answering a login request: %v\n", err)
				}
			case <-rctx.Done():
				return
			}
		}
	}()

	// Serve first, so the browser finds the page, then open or print it.
	url := srv.LoginURL()
	if *open {
		var o *dash.Opener
		if o, err = openBrowser(h, url, launch); err == nil {
			opener.Store(o)
			fmt.Fprintf(out, "ak dash: opened the dashboard in your browser; it serves on %s\n", ln.Addr())
		} else {
			fmt.Fprintf(out, "ak dash: %v\n", err)
		}
	}
	if opener.Load() == nil {
		fmt.Fprintf(out, "ak dash: open %s (good once, for %s)\n", url, dash.TokenTTL)
	}

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	hs.Shutdown(sctx)
	if err := <-served; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// openBrowser writes the 0600 redirect page and hands only its path to the
// browser, so the token never shows in argv.
func openBrowser(h, url string, launch func([]string) error) (*dash.Opener, error) {
	o, err := dash.WriteOpener(h, url, dash.TokenTTL)
	if err != nil {
		return nil, err
	}
	argv, err := dash.BrowserArgv(runtime.GOOS, o.Path)
	if err == nil {
		err = launch(argv)
	}
	if err != nil {
		o.Remove()
		return nil, err
	}
	return o, nil
}

// launchGrace is how long launch waits for the opener to fail. xdg-open
// and open hand off and exit at once, so a nonzero exit within it means no
// browser opened, as on a headless or SSH session.
var launchGrace = 5 * time.Second

func launch(argv []string) error {
	c := exec.Command(argv[0], argv[1:]...)
	if err := c.Start(); err != nil {
		return fmt.Errorf("couldn't open a browser (%v), so open this address yourself", err)
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("couldn't open a browser (%s %v), so open this address yourself", argv[0], err)
		}
	case <-time.After(launchGrace):
	}
	return nil
}

// dashWrite runs one memory action in a write transaction on ak.db, opened
// per action as ak memory does. It checks the schema generation read-only
// first, since store.Open migrates: a newer ak dash would otherwise upgrade
// the running supervisor's database and then pass the check.
func dashWrite(path string, f func(tx *sql.Tx) error) error {
	s, err := openDashWrite(path)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.Tx(f)
}

// dashSend queues one lane action from the page through
// supervisor.SendDash, the send core the captain's tools share, on a write
// handle opened as dashWrite opens one.
func dashSend(path string, now int64, kind, laneID, nonce string, c supervisor.Command) (int64, bool, error) {
	s, err := openDashWrite(path)
	if err != nil {
		return 0, false, err
	}
	defer s.Close()
	return supervisor.SendDash(s, now, kind, laneID, nonce, c)
}

// dashSubmit queues a new lane from the page through
// captain.Service.SubmitDash, so it runs submit_task's checks, on a write
// handle opened as dashWrite opens one.
func dashSubmit(h, nonce string, c supervisor.Command) (string, int64, error) {
	s, err := openDashWrite(supervisor.DBPath(h))
	if err != nil {
		return "", 0, err
	}
	defer s.Close()
	svc := &captain.Service{S: s, Home: h, Setup: &captain.Setup{Home: h, GH: envOr("AK_GH", "gh")}}
	return svc.SubmitDash(nonce, c)
}

// dashSetMode sets the presence mode from the dashboard header through
// captain.Service.SetModeBrief, as ak mode does, on a write handle opened as
// dashWrite opens one. The Service has no Ensure, so the page never starts
// a supervisor, and the session it records is "dash". ws names the one
// workspace to set, "" for every active one.
func dashSetMode(h, mode, words, back, ws string) (*captain.Brief, error) {
	s, err := openDashWrite(supervisor.DBPath(h))
	if err != nil {
		return nil, err
	}
	defer s.Close()
	_, b, err := (&captain.Service{S: s, Home: h}).SetModeBrief(mode, words,
		captain.AwayOptions{ExpectedReturn: back, Session: "dash", Workspace: ws})
	return b, err
}

func openDashWrite(path string) (*store.Store, error) {
	p, err := store.OpenPeek(path)
	if err != nil {
		return nil, err
	}
	err = store.CheckSchemaGen(p.DB)
	p.Close()
	if err != nil {
		return nil, err
	}
	return store.Open(path)
}
