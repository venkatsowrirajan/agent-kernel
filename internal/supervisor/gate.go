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
	"time"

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
// below 0 (CPUs and Quota 0), and the gate skips its check.
type Resources struct {
	Load1 float64 // 1-minute load average, of the whole machine
	CPUs  float64 // online CPUs
	// Quota is the cgroup's CPU quota in CPUs, and CPUUsed the CPUs it used
	// over the last ioWindow. With a quota the gate judges CPUUsed against
	// it, not the machine's load against CPUs.
	Quota, CPUUsed float64
	MemAvail       int64   // bytes, the cgroup's room if lower than MemAvailable
	DiskFree       int64   // bytes free to an unprivileged user
	IOWait         float64 // percent of CPU time over the last ioWindow
}

// Unknown is a sample with nothing known, what a host without /proc gives.
var Unknown = Resources{Load1: -1, CPUUsed: -1, MemAvail: -1, DiskFree: -1, IOWait: -1}

// ResourceReader samples the host. The supervisor calls both from the tick
// only: Sample each tick while the gate is on, which keeps the I/O wait's
// window, and Read when a start needs the gate.
type ResourceReader interface {
	Sample()
	Read() Resources
}

const gib = 1 << 30

// ioWindow is how far back the I/O wait and the cgroup's CPU use look.
const ioWindow = 20 * time.Second

// Hold says what holds a launch back, or "" when nothing does. A value at
// its limit passes, and so does one the host didn't give (below 0).
func (g Gate) Hold(r Resources) string {
	if r.Quota > 0 {
		// The machine's load counts other tenants' work, which the quota
		// keeps from this cgroup's CPUs.
		if limit := g.MaxLoad * r.Quota; g.MaxLoad > 0 && r.CPUUsed > limit {
			return fmt.Sprintf("cpu %.1f > %.1f of %s", r.CPUUsed, limit, fmtNum(r.Quota))
		}
	} else if limit := g.MaxLoad * r.CPUs; g.MaxLoad > 0 && r.CPUs > 0 && r.Load1 > limit {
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

// procResources reads the host from /proc, /sys and the cgroup v2 files
// under root, and the free space of the filesystem holding dir.
type procResources struct {
	root, dir string
	now       func() time.Time
	stats     []cpuStat // /proc/stat's counters over the last ioWindow, oldest first
	usage     []cpuUse  // the cgroup's cpu.stat usage over the last ioWindow, oldest first
}

type cpuStat struct {
	at            time.Time
	ioWait, total uint64
}

type cpuUse struct {
	at   time.Time
	usec uint64
}

// NewProcResources reads the host this process runs on. dir is where the
// worktrees live; while it doesn't exist the nearest parent that does
// counts.
func NewProcResources(dir string) ResourceReader {
	return &procResources{root: "/", dir: dir, now: time.Now}
}

func (p *procResources) read(name string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(p.root, name))
	return strings.TrimSpace(string(b)), err == nil
}

func (p *procResources) Read() Resources {
	r := Unknown
	if s, ok := p.read("proc/loadavg"); ok {
		if f := strings.Fields(s); len(f) > 0 {
			if v, err := strconv.ParseFloat(f[0], 64); err == nil && v >= 0 {
				r.Load1 = v
			}
		}
	}
	if r.Load1 >= 0 {
		r.CPUs = float64(p.cpus())
	}
	// A quota above the machine's CPUs can't be used.
	if r.Quota = p.cgroupCPUs(); r.CPUs > 0 && r.Quota > r.CPUs {
		r.Quota = r.CPUs
	}
	if r.Quota > 0 {
		r.CPUUsed = p.cpuUsed()
	}
	if s, ok := p.read("proc/meminfo"); ok {
		for line := range strings.SplitSeq(s, "\n") {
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
	if m := p.cgroupMem(); m >= 0 && (r.MemAvail < 0 || m < r.MemAvail) {
		r.MemAvail = m
	}
	r.IOWait = p.ioWaitPct()
	r.DiskFree = diskFree(existing(p.dir))
	return r
}

// cpus counts the online CPUs from /sys, else the ones this process may use.
func (p *procResources) cpus() int {
	s, ok := p.read("sys/devices/system/cpu/online")
	if !ok {
		return runtime.NumCPU()
	}
	n := 0
	for part := range strings.SplitSeq(s, ",") {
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

// cgroup is this process's cgroup v2 directory, relative to root, or "" if
// it isn't in one.
func (p *procResources) cgroup() string {
	s, ok := p.read("proc/self/cgroup")
	if !ok {
		return ""
	}
	for line := range strings.SplitSeq(s, "\n") {
		if path, ok := strings.CutPrefix(line, "0::"); ok {
			return filepath.Join("sys/fs/cgroup", filepath.Clean("/"+path))
		}
	}
	return ""
}

// cgroupCPUs is the cgroup's CPU quota in CPUs (cpu.max's quota over its
// period), or 0 when it has none or it can't be read.
func (p *procResources) cgroupCPUs() float64 {
	dir := p.cgroup()
	if dir == "" {
		return 0
	}
	s, ok := p.read(filepath.Join(dir, "cpu.max"))
	f := strings.Fields(s)
	if !ok || len(f) != 2 || f[0] == "max" {
		return 0
	}
	quota, err1 := strconv.ParseFloat(f[0], 64)
	period, err2 := strconv.ParseFloat(f[1], 64)
	if err1 != nil || err2 != nil || quota <= 0 || period <= 0 {
		return 0
	}
	return quota / period
}

// cgroupMem is the memory the cgroup can still take before memory.max:
// the limit less what it uses, not counting file page cache the kernel can
// drop under pressure (active_file and inactive_file, less shmem, which
// lives in the file lists but can't be dropped). It is -1 with no limit, or
// when the files can't be read.
func (p *procResources) cgroupMem() int64 {
	dir := p.cgroup()
	if dir == "" {
		return -1
	}
	num := func(name string) int64 {
		s, ok := p.read(filepath.Join(dir, name))
		v, err := strconv.ParseInt(s, 10, 64)
		if !ok || err != nil || v < 0 {
			return -1
		}
		return v
	}
	limit, used := num("memory.max"), num("memory.current")
	if limit < 0 || used < 0 {
		return -1 // "max" is no limit
	}
	stat, ok := p.read(filepath.Join(dir, "memory.stat"))
	if !ok {
		return -1
	}
	vals := map[string]int64{}
	for line := range strings.SplitSeq(stat, "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			if v, err := strconv.ParseInt(f[1], 10, 64); err == nil && v >= 0 {
				vals[f[0]] = v
			}
		}
	}
	active, ok1 := vals["active_file"]
	inactive, ok2 := vals["inactive_file"]
	shmem, ok3 := vals["shmem"]
	if !ok1 || !ok2 || !ok3 {
		return -1
	}
	cache := max(active+inactive-shmem, 0)
	return max(limit-max(used-cache, 0), 0)
}

// Sample reads /proc/stat's counters and the cgroup's CPU use into their
// windows. A read that fails or goes back (a reset) starts its window over.
func (p *procResources) Sample() {
	now := p.now()
	c, ok := p.cpuStat()
	if n := len(p.stats); !ok || n > 0 && (c.total < p.stats[n-1].total || c.ioWait < p.stats[n-1].ioWait) {
		p.stats = nil
	}
	if ok {
		c.at = now
		p.stats = trim(append(p.stats, c), func(c cpuStat) time.Time { return c.at }, now)
	}
	u, ok := p.cgroupUsage()
	if n := len(p.usage); !ok || n > 0 && u < p.usage[n-1].usec {
		p.usage = nil
	}
	if ok {
		p.usage = trim(append(p.usage, cpuUse{at: now, usec: u}), func(u cpuUse) time.Time { return u.at }, now)
	}
}

// trim drops the samples before the window that ends at now, but keeps the
// newest one at or past its start, so the window spans it even when ticks
// were slow.
func trim[T any](s []T, at func(T) time.Time, now time.Time) []T {
	i := 0
	for i+1 < len(s) && !at(s[i+1]).After(now.Add(-ioWindow)) {
		i++
	}
	return s[i:]
}

// cgroupUsage is usage_usec from the cgroup's cpu.stat: the CPU time it has
// used, in microseconds.
func (p *procResources) cgroupUsage() (uint64, bool) {
	dir := p.cgroup()
	if dir == "" {
		return 0, false
	}
	s, ok := p.read(filepath.Join(dir, "cpu.stat"))
	if !ok {
		return 0, false
	}
	for line := range strings.SplitSeq(s, "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "usage_usec" {
			v, err := strconv.ParseUint(f[1], 10, 64)
			return v, err == nil
		}
	}
	return 0, false
}

// cpuUsed is how many CPUs the cgroup used over the window, or -1 until the
// window holds two samples with time between them.
func (p *procResources) cpuUsed() float64 {
	if len(p.usage) < 2 {
		return -1
	}
	a, z := p.usage[0], p.usage[len(p.usage)-1]
	d := z.at.Sub(a.at).Microseconds()
	if d <= 0 {
		return -1
	}
	return float64(z.usec-a.usec) / float64(d)
}

func (p *procResources) cpuStat() (cpuStat, bool) {
	s, ok := p.read("proc/stat")
	line, _, _ := strings.Cut(s, "\n")
	f := strings.Fields(line)
	if !ok || len(f) < 6 || f[0] != "cpu" {
		return cpuStat{}, false
	}
	var c cpuStat
	for i, s := range f[1:] {
		v, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return cpuStat{}, false
		}
		// guest and guest_nice (9 and 10) are already in user and nice.
		if i < 8 {
			c.total += v
		}
		if i == 4 {
			c.ioWait = v
		}
	}
	return c, true
}

// ioWaitPct is the share of CPU time spent in I/O wait over the window, or
// -1 until the window holds two samples with time between them.
func (p *procResources) ioWaitPct() float64 {
	if len(p.stats) < 2 {
		return -1
	}
	a, z := p.stats[0], p.stats[len(p.stats)-1]
	if z.total <= a.total {
		return -1
	}
	return 100 * float64(z.ioWait-a.ioWait) / float64(z.total-a.total)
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
	// checks are the lanes whose checks it held, and checksWhy why.
	checks    []string
	checksWhy string
}

// GateSettle is how long a start has to show in the load before the gate
// lets another one through while something runs. The 1-minute load
// average trails, so without it a burst could fill every free slot at
// once.
const GateSettle = 45 // seconds

// settling is what the gate says while it waits out GateSettle.
var settling = fmt.Sprintf("settling after the last start (one per %ds)", GateSettle)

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
// Past that, the host must have room and the last start must have had
// GateSettle to show in it.
func (sv *Supervisor) gated(busy int) string {
	if busy == 0 || !sv.cfg.Gate.On() {
		return ""
	}
	if short := sv.hostShort(); short != "" {
		return short
	}
	if sv.now()-sv.lastStart < GateSettle {
		return settling
	}
	return ""
}

// started notes a start (a launch or checks) for GateSettle.
func (sv *Supervisor) started() {
	if sv.cfg.Gate.On() {
		sv.lastStart = sv.now()
	}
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
	// Waits are queued lanes the pass tried to launch that wait on
	// something of their own, by lane id.
	Waits map[string]string `json:"waits,omitempty"`
}

// LaneText is why queued lane id waits: its own wait if the pass found
// one, else Text.
func (h LaunchHold) LaneText(id string) string {
	if w := h.Waits[id]; w != "" {
		return w
	}
	return h.Text()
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
