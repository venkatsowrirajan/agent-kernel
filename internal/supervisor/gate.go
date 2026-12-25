package supervisor

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Gate holds a queued lane back while the host is short of CPU, memory, disk
// or I/O. MaxLive stays the ceiling above it. A zero field turns its check
// off, so the zero Gate holds nothing.
type Gate struct {
	MaxLoad   float64 // 1-minute load average per online CPU
	MinMemGB  float64 // MemAvailable, in GiB
	MinDiskGB float64 // free space where the worktrees live, in GiB
	MaxIOWait float64 // percent of CPU time in I/O wait since the last sample
}

// DefaultGate is the gate a supervisor gets when the environment sets none.
var DefaultGate = Gate{MaxLoad: 0.8, MinMemGB: 4, MinDiskGB: 5, MaxIOWait: 50}

// GateSettings are the gate's variables, with their defaults as text, in the
// order the docs list them.
var GateSettings = []Setting{
	{Name: "AK_LAUNCH_MAX_LOAD", Default: fmtNum(DefaultGate.MaxLoad)},
	{Name: "AK_LAUNCH_MIN_MEM_GB", Default: fmtNum(DefaultGate.MinMemGB)},
	{Name: "AK_LAUNCH_MIN_DISK_GB", Default: fmtNum(DefaultGate.MinDiskGB)},
	{Name: "AK_LAUNCH_MAX_IOWAIT", Default: fmtNum(DefaultGate.MaxIOWait)},
}

func fmtNum(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// GateFromEnv reads the gate's variables, each a number at or above 0, with
// 0 turning that check off. An unset variable keeps its default. A bad one
// keeps its default too, and is returned as the error.
func GateFromEnv(getenv func(string) string) (Gate, error) {
	g := DefaultGate
	fields := []*float64{&g.MaxLoad, &g.MinMemGB, &g.MinDiskGB, &g.MaxIOWait}
	var bad []string
	for i, s := range GateSettings {
		v := strings.TrimSpace(getenv(s.Name))
		if v == "" {
			continue
		}
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f < 0 || math.IsNaN(f) || math.IsInf(f, 0) {
			bad = append(bad, fmt.Sprintf("%s: want a number, 0 or more, got %q", s.Name, v))
			continue
		}
		*fields[i] = f
	}
	if bad != nil {
		return g, fmt.Errorf("%s", strings.Join(bad, "; "))
	}
	return g, nil
}

// Resources is one sample of the host. A field the host doesn't give is
// below 0 (CPUs 0), and the gate skips its check.
type Resources struct {
	Load1    float64 // 1-minute load average
	CPUs     int     // online CPUs
	MemAvail int64   // bytes
	DiskFree int64   // bytes free to an unprivileged user
	IOWait   float64 // percent of CPU time since the last sample
}

// Unknown is a sample with nothing known, what a host without /proc gives.
var Unknown = Resources{Load1: -1, MemAvail: -1, DiskFree: -1, IOWait: -1}

// ResourceReader samples the host. Read may keep state between calls (the
// I/O wait is a delta), and the supervisor calls it from the tick only.
type ResourceReader interface{ Read() Resources }

const gib = 1 << 30

// Hold says what holds a launch back, or "" when nothing does. A value at
// its limit passes, and so does one the host didn't give (below 0).
func (g Gate) Hold(r Resources) string {
	if limit := g.MaxLoad * float64(r.CPUs); g.MaxLoad > 0 && r.CPUs > 0 && r.Load1 > limit {
		return fmt.Sprintf("load %.1f > %.1f", r.Load1, limit)
	}
	if r.MemAvail >= 0 && float64(r.MemAvail) < g.MinMemGB*gib {
		return fmt.Sprintf("memory %.1f GiB available < %.1f GiB", float64(r.MemAvail)/gib, g.MinMemGB)
	}
	if r.DiskFree >= 0 && float64(r.DiskFree) < g.MinDiskGB*gib {
		return fmt.Sprintf("disk %.1f GiB free < %.1f GiB", float64(r.DiskFree)/gib, g.MinDiskGB)
	}
	if g.MaxIOWait > 0 && r.IOWait > g.MaxIOWait {
		return fmt.Sprintf("iowait %.0f%% > %.0f%%", r.IOWait, g.MaxIOWait)
	}
	return ""
}

// On says whether any check is on.
func (g Gate) On() bool { return g != Gate{} }

// procResources reads the host from /proc and /sys under root, and the free
// space of the filesystem holding dir.
type procResources struct {
	root, dir     string
	ioWait, total uint64 // /proc/stat's counters at the last read
}

// NewProcResources reads the host this process runs on. dir is where the
// worktrees live; while it doesn't exist the nearest parent that does
// counts.
func NewProcResources(dir string) ResourceReader { return &procResources{root: "/", dir: dir} }

func (p *procResources) Read() Resources {
	r := Unknown
	if b, err := os.ReadFile(filepath.Join(p.root, "proc/loadavg")); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			if v, err := strconv.ParseFloat(f[0], 64); err == nil && v >= 0 {
				r.Load1 = v
			}
		}
	}
	if r.Load1 >= 0 {
		r.CPUs = p.cpus()
	}
	if b, err := os.ReadFile(filepath.Join(p.root, "proc/meminfo")); err == nil {
		for line := range strings.SplitSeq(string(b), "\n") {
			if rest, ok := strings.CutPrefix(line, "MemAvailable:"); ok {
				if f := strings.Fields(rest); len(f) == 2 && f[1] == "kB" {
					if v, err := strconv.ParseInt(f[0], 10, 64); err == nil && v >= 0 {
						r.MemAvail = v << 10
					}
				}
				break
			}
		}
	}
	r.IOWait = p.ioWaitPct()
	r.DiskFree = diskFree(existing(p.dir))
	return r
}

// cpus counts the online CPUs from /sys, else the ones this process may use.
func (p *procResources) cpus() int {
	b, err := os.ReadFile(filepath.Join(p.root, "sys/devices/system/cpu/online"))
	if err != nil {
		return runtime.NumCPU()
	}
	n := 0
	for part := range strings.SplitSeq(strings.TrimSpace(string(b)), ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		a, err1 := strconv.Atoi(lo)
		z := a
		var err2 error
		if isRange {
			z, err2 = strconv.Atoi(hi)
		}
		if err1 != nil || err2 != nil || z < a {
			return runtime.NumCPU()
		}
		n += z - a + 1
	}
	return n
}

// ioWaitPct is the share of CPU time spent in I/O wait since the last read,
// or -1 on the first read or when /proc/stat can't be read.
func (p *procResources) ioWaitPct() float64 {
	b, err := os.ReadFile(filepath.Join(p.root, "proc/stat"))
	if err != nil {
		return -1
	}
	line, _, _ := strings.Cut(string(b), "\n")
	f := strings.Fields(line)
	if len(f) < 6 || f[0] != "cpu" {
		return -1
	}
	var total, iowait uint64
	for i, s := range f[1:] {
		v, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return -1
		}
		// guest and guest_nice (9 and 10) are already in user and nice.
		if i < 8 {
			total += v
		}
		if i == 4 {
			iowait = v
		}
	}
	prevIO, prevTotal := p.ioWait, p.total
	p.ioWait, p.total = iowait, total
	if prevTotal == 0 || total <= prevTotal || iowait < prevIO {
		return -1
	}
	return 100 * float64(iowait-prevIO) / float64(total-prevTotal)
}

// existing is dir, or its nearest parent that exists.
func existing(dir string) string {
	for {
		if _, err := os.Stat(dir); err == nil {
			return dir
		}
		up := filepath.Dir(dir)
		if up == dir {
			return dir
		}
		dir = up
	}
}

// tickGate is one tick's view of the gate: the host sampled at most once,
// and the verifying lanes whose checks it held back.
type tickGate struct {
	sampled bool
	short   string
	checks  []string
}

// hostShort says what the host is short of, or "" if nothing, sampling it
// at most once a tick and only when a start asks.
func (sv *Supervisor) hostShort() string {
	if !sv.gate.sampled {
		sv.gate.short, sv.gate.sampled = sv.cfg.Gate.Hold(sv.cfg.Resources.Read()), true
	}
	return sv.gate.short
}

// gated says what holds back a start that would add to busy things already
// running (worker runs, worktree preps and checks), or "". The first is
// never held, so a busy host can't leave the kernel with nothing running.
func (sv *Supervisor) gated(busy int) string {
	if busy == 0 || !sv.cfg.Gate.On() {
		return ""
	}
	return sv.hostShort()
}

// runningChecks counts the checks still running.
func (sv *Supervisor) runningChecks() int {
	sv.checksMu.Lock()
	defer sv.checksMu.Unlock()
	n := 0
	for _, j := range sv.checks {
		if !j.ended() {
			n++
		}
	}
	return n
}

// LaunchHold is what the leader's last launch pass found: how many lanes
// held a slot, the cap, and what held a launch back on resources, if
// anything did. The supervisor writes it to store.LaunchHoldMeta when it
// changes, and status reads it to say why a queued lane isn't starting.
type LaunchHold struct {
	Live int    `json:"live"`
	Max  int    `json:"max"`
	Held string `json:"held,omitempty"`
	// Checks are the verifying lanes whose checks the gate held back this
	// tick, and ChecksHeld why.
	Checks     []string `json:"checks,omitempty"`
	ChecksHeld string   `json:"checks_held,omitempty"`
}

// ChecksText is why lane id's checks wait, or "" when they don't.
func (h LaunchHold) ChecksText(id string) string {
	if h.ChecksHeld == "" || !slices.Contains(h.Checks, id) {
		return ""
	}
	return "checks held: " + h.ChecksHeld
}

// Text is why a queued lane waits, or "" when nothing holds it and it
// starts on the next pass.
func (h LaunchHold) Text() string {
	switch {
	case h.Max > 0 && h.Live >= h.Max:
		return fmt.Sprintf("cap reached (%d/%d live)", h.Live, h.Max)
	case h.Held != "":
		return "held: " + h.Held
	}
	return ""
}

// ReadLaunchHold reads what the current leader last recorded. known is
// false when there is no leader, or it recorded nothing (an older ak).
func ReadLaunchHold(q store.Q) (h LaunchHold, known bool, err error) {
	v, known, err := store.LeaderBoard(q, store.LaunchHoldMeta)
	if err != nil || !known {
		return h, false, err
	}
	if json.Unmarshal([]byte(v), &h) != nil {
		return LaunchHold{}, false, nil
	}
	return h, true, nil
}

// noteLaunchHold records h for status when it differs from the last record.
// Only status reads it, so a failed write is logged and tried again on the
// next pass.
func (sv *Supervisor) noteLaunchHold(h LaunchHold) {
	if sv.lastHold != nil && reflect.DeepEqual(*sv.lastHold, h) {
		return
	}
	b, _ := json.Marshal(h)
	if err := store.SetMeta(sv.S.DB, store.LaunchHoldMeta, fmt.Sprintf("%d:%s", sv.epoch, b)); err != nil {
		sv.logf("recording the launch hold: %v", err)
		return
	}
	sv.lastHold = &h
}
