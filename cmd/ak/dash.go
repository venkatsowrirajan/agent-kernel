package main

import (
	"context"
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
	"syscall"
	"time"

	"github.com/venkata91/agent-kernel/internal/captain"
	"github.com/venkata91/agent-kernel/internal/dash"
)

// dashCmd serves the dashboard on a loopback address until interrupted. It
// never writes ak.db, takes the leader lock or ticks.
func dashCmd(args []string) error {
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
	var opener *dash.Opener
	defer func() {
		if opener != nil {
			opener.Remove() // Ctrl-C or SIGTERM before anyone logged in
		}
	}()
	srv, err := dash.New(dash.Config{
		Leader: func() bool { return captain.Leader(h) != nil },
		OnLogin: func() {
			if opener != nil {
				opener.Remove()
			}
		},
	}, ln.Addr().(*net.TCPAddr))
	if err != nil {
		return err
	}

	url := srv.LoginURL()
	if *open {
		if opener, err = openBrowser(h, url, launch); err == nil {
			fmt.Fprintf(out, "ak dash: opened the dashboard in your browser; it serves on %s\n", ln.Addr())
		} else {
			fmt.Fprintf(os.Stderr, "ak dash: %v\n", err)
		}
	}
	if opener == nil {
		fmt.Fprintf(out, "ak dash: open %s (good once, for %s)\n", url, dash.TokenTTL)
	}

	go srv.Run(ctx)
	hs := &http.Server{Handler: srv, ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(_ net.Listener) context.Context { return ctx }}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		hs.Shutdown(sctx)
	}()
	if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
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

func launch(argv []string) error {
	c := exec.Command(argv[0], argv[1:]...)
	if err := c.Start(); err != nil {
		return fmt.Errorf("couldn't open a browser (%v); open the printed address yourself", err)
	}
	go c.Wait()
	return nil
}
