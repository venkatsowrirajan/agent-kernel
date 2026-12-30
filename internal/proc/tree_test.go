package proc

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Below finds a child's child and sees the CPU a busy one uses. It reads
// procfs on Linux and ps on macOS.
func TestTableBelow(t *testing.T) {
	// sh spins and starts a sleep below it.
	cmd := exec.Command("sh", "-c", `sleep 600 & while :; do :; done`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); cmd.Wait() })
	tree := func(pid int) ([]Usage, bool) {
		t, ok := ReadTable()
		if !ok {
			return nil, false
		}
		return t.Below(pid)
	}
	find := func(pid int) (Usage, bool) {
		us, ok := tree(os.Getpid())
		if !ok {
			t.Fatal("no tree for this process")
		}
		for _, u := range us {
			if u.PID == pid {
				return u, true
			}
		}
		return Usage{}, false
	}
	var sh Usage
	var sleep bool
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		sh, _ = find(cmd.Process.Pid)
		us, _ := tree(cmd.Process.Pid)
		sleep = len(us) == 1 && strings.HasSuffix(us[0].Cmd, "sleep")
		if sh.CPU >= 200*time.Millisecond && sleep {
			break
		}
	}
	if sh.CPU < 200*time.Millisecond || !sleep {
		t.Fatalf("spinning sh %+v, sleep below it %v", sh, sleep)
	}
	if sh.After < 0 || sh.After > time.Hour {
		t.Fatalf("sh started %v after the test", sh.After)
	}
	if _, ok := tree(1 << 30); ok {
		t.Fatal("a pid that isn't running has a tree")
	}
}

// ps's output, as macOS prints it, parses to the same tree.
func TestPSTable(t *testing.T) {
	out := []byte(`    1     0 10-02:03:04   1:02.50 /sbin/launchd
  100     1    01:00:00   0:00.10 claude
  200   100       00:30   0:12.25 go test ./...
  300   200       00:10 125:00.00 /tmp/x.test
  400     1       00:05   0:01.00 other
`)
	rows, ok := psTable(out)
	if !ok || len(rows) != 5 {
		t.Fatalf("rows %+v", rows)
	}
	us, ok := Table{rows}.Below(100)
	if !ok || len(us) != 2 {
		t.Fatalf("below 100: %+v", us)
	}
	if u := us[0]; u.PID != 200 || u.Cmd != "go test ./..." || u.CPU != 12250*time.Millisecond || u.After != 3570*time.Second {
		t.Fatalf("go test %+v", u)
	}
	if u := us[1]; u.PID != 300 || u.CPU != 125*time.Minute || u.After != 3590*time.Second {
		t.Fatalf("test binary %+v", u)
	}
	if s, ok := clockSeconds("10-02:03:04"); !ok || s != 10*86400+2*3600+3*60+4 {
		t.Fatalf("days: %v %v", s, ok)
	}
	for _, bad := range []string{"", "12", "a:b", "1:2:3:4", "x-01:00"} {
		if _, ok := clockSeconds(bad); ok {
			t.Fatalf("%q parsed", bad)
		}
	}
}
