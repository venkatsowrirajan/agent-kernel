package proc

import (
	"bytes"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Usage is a process below a root and the CPU time it has used.
type Usage struct {
	P
	// CPU is the time it and the children it waited for have used.
	CPU time.Duration
	// After is how long after the root it started.
	After time.Duration
}

// row is one process in the table: start is in seconds on a clock shared
// by every row of one read.
type row struct {
	p     P
	ppid  int
	start float64
	cpu   time.Duration
}

// clkTck is Linux's USER_HZ, the unit of /proc/<pid>/stat's times. It is
// 100 on every architecture Go runs Linux on.
const clkTck = 100

// Table is the running processes at one read.
type Table struct{ rows []row }

// ReadTable reads the process table: procfs on Linux, ps elsewhere. ok is
// false when it can't be read here.
func ReadTable() (Table, bool) {
	rows, ok := readTable()
	return Table{rows}, ok
}

// Below returns the processes below pid, not pid itself, with the CPU time
// each has used. ok is false when pid isn't running.
func (t Table) Below(pid int) ([]Usage, bool) {
	rows := t.rows
	kids := map[int][]row{}
	var root *row
	for i := range rows {
		if rows[i].p.PID == pid {
			root = &rows[i]
		}
		kids[rows[i].ppid] = append(kids[rows[i].ppid], rows[i])
	}
	if root == nil {
		return nil, false
	}
	var out []Usage
	seen := map[int]bool{pid: true}
	for queue := []int{pid}; len(queue) > 0; queue = queue[1:] {
		for _, k := range kids[queue[0]] {
			if seen[k.p.PID] {
				continue
			}
			seen[k.p.PID] = true
			after := time.Duration((k.start - root.start) * float64(time.Second))
			out = append(out, Usage{P: k.p, CPU: k.cpu, After: after})
			queue = append(queue, k.p.PID)
		}
	}
	return out, true
}

func readTable() ([]row, bool) {
	if _, err := os.Stat("/proc/self/stat"); err == nil {
		return procTable()
	}
	// No procfs (macOS). -S adds the CPU time of exited children, as
	// procfs's cutime and cstime do.
	out, err := exec.Command("ps", "-A", "-S", "-o", "pid=,ppid=,etime=,time=,comm=").Output()
	if err != nil {
		return nil, false
	}
	return psTable(out)
}

func procTable() ([]row, bool) {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil, false
	}
	var rows []row
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue // gone since ReadDir
		}
		if r, ok := statRow(pid, b); ok {
			rows = append(rows, r)
		}
	}
	return rows, len(rows) > 0
}

// statRow parses /proc/<pid>/stat. Zombies are left out, as StartTime
// leaves them out.
func statRow(pid int, b []byte) (row, bool) {
	open, end := bytes.IndexByte(b, '('), bytes.LastIndexByte(b, ')')
	if open < 0 || end < open {
		return row{}, false
	}
	// Fields after the command, from state (field 3): ppid is field 4,
	// utime, stime, cutime and cstime 14 to 17, starttime 22.
	f := strings.Fields(string(b[end+1:]))
	if len(f) < 20 || f[0] == "Z" || f[0] == "X" {
		return row{}, false
	}
	n := func(i int) int64 { v, _ := strconv.ParseInt(f[i], 10, 64); return v }
	ticks := n(11) + n(12) + n(13) + n(14)
	return row{
		p:     P{PID: pid, Start: f[19], Cmd: string(b[open+1 : end])},
		ppid:  int(n(1)),
		start: float64(n(19)) / clkTck,
		cpu:   time.Duration(ticks) * time.Second / clkTck,
	}, true
}

// psTable parses ps -o pid=,ppid=,etime=,time=,comm= output.
func psTable(out []byte) ([]row, bool) {
	var rows []row
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		age, ok1 := clockSeconds(f[2])
		cpu, ok2 := clockSeconds(f[3])
		if err1 != nil || err2 != nil || !ok1 || !ok2 {
			continue
		}
		cmd := strings.Join(f[4:], " ")
		// The start is minus the age, so a younger process starts later.
		rows = append(rows, row{p: P{PID: pid, Cmd: cmd}, ppid: ppid, start: -age,
			cpu: time.Duration(cpu * float64(time.Second))})
	}
	return rows, len(rows) > 0
}

// clockSeconds parses ps's [[dd-]hh:]mm:ss[.cc], where macOS lets the
// minutes of a CPU time pass 59.
func clockSeconds(s string) (float64, bool) {
	var days float64
	if d, rest, ok := strings.Cut(s, "-"); ok {
		n, err := strconv.Atoi(d)
		if err != nil {
			return 0, false
		}
		days, s = float64(n), rest
	}
	parts := strings.Split(s, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, false
	}
	var secs float64
	for _, p := range parts {
		v, err := strconv.ParseFloat(p, 64)
		if err != nil || v < 0 {
			return 0, false
		}
		secs = secs*60 + v
	}
	return days*86400 + secs, true
}
