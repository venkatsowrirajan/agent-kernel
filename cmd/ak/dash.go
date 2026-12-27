package main

import (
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
	"sync/atomic"
	"syscall"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/dash"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// dashCmd serves the dashboard on a loopback address until interrupted. It
// never takes the leader lock or ticks. It writes ak.db only for a Memory
// tab action, in one transaction per action, and to queue a lane action
// through supervisor.SendDash.
func dashCmd(args []string) error {
	if os.Getenv("AK_TOKEN") != "" {
		return errors.New("ak dash is the user's own view of the kernel, and this is a worker run (AK_TOKEN is set). " +
			"Report through the worker tools instead")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runDash(ctx, args, launch, os.Stdout)
}

// runDash is dashCmd until ctx ends, with the browser launcher and output
// passed in for tests.
func runDash(ctx context.Context, args []string, launch func([]string) error, out io.Writer) error {
	fs := flag.NewFlagSet("dash", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:0", "loopback address to serve on (port 0 picks a free one)")
	open := fs.Bool("open", false, "open the dashboard in your browser")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("dash takes no arguments, got %q", fs.Args())
	}
	h := home()
	ln, err := dash.Listen(*addr)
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
