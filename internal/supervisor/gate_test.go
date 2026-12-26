package supervisor

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// Each check holds only past its limit, a value at the limit passes, and a
// check that is off or has nothing to read passes.
func TestGateHold(t *testing.T) {
	g := Gate{MaxLoad: 0.8, MinMemGB: 4, MinDiskGB: 5, MaxIOWait: 50}
	ok := Resources{Load1: 1, CPUs: 10, MemAvail: 8 * gib, DiskFree: 8 * gib, IOWait: 10}
	with := func(f func(*Resources)) Resources { r := ok; f(&r); return r }
	for _, c := range []struct {
		name string
		g    Gate
		r    Resources
		want string
	}{
		{"all fine", g, ok, ""},
		{"load at limit", g, with(func(r *Resources) { r.Load1 = 8 }), ""},
		{"load over", g, with(func(r *Resources) { r.Load1 = 8.05 }), "load 8.1 > 8.0"},
		{"load over, unknown cpus", g, with(func(r *Resources) { r.Load1, r.CPUs = 80, 0 }), ""},
		{"load unknown", g, with(func(r *Resources) { r.Load1 = -1 }), ""},
		{"load check off", Gate{MinMemGB: 4}, with(func(r *Resources) { r.Load1 = 80 }), ""},
		{"memory at floor", g, with(func(r *Resources) { r.MemAvail = 4 * gib }), ""},
		{"memory under", g, with(func(r *Resources) { r.MemAvail = 4*gib - 1 }), "memory 4.0 GiB available < 4.0 GiB"},
		{"memory empty", g, with(func(r *Resources) { r.MemAvail = 0 }), "memory 0.0 GiB available < 4.0 GiB"},
		{"memory unknown", g, with(func(r *Resources) { r.MemAvail = -1 }), ""},
		{"memory check off", Gate{MaxLoad: 0.8}, with(func(r *Resources) { r.MemAvail = 0 }), ""},
		{"disk at floor", g, with(func(r *Resources) { r.DiskFree = 5 * gib }), ""},
		{"disk under", g, with(func(r *Resources) { r.DiskFree = 2 * gib }), "disk 2.0 GiB free < 5.0 GiB"},
		{"disk empty", g, with(func(r *Resources) { r.DiskFree = 0 }), "disk 0.0 GiB free < 5.0 GiB"},
		{"disk unknown", g, with(func(r *Resources) { r.DiskFree = -1 }), ""},
		{"disk check off", Gate{MaxLoad: 0.8}, with(func(r *Resources) { r.DiskFree = 0 }), ""},
		{"iowait at limit", g, with(func(r *Resources) { r.IOWait = 50 }), ""},
		{"iowait over", g, with(func(r *Resources) { r.IOWait = 62 }), "iowait 62% > 50%"},
		{"iowait none known", g, with(func(r *Resources) { r.IOWait = -1 }), ""},
		{"iowait zero", g, with(func(r *Resources) { r.IOWait = 0 }), ""},
		{"iowait check off", Gate{MaxLoad: 0.8}, with(func(r *Resources) { r.IOWait = 100 }), ""},
		{"load first", g, Resources{Load1: 99, CPUs: 10, IOWait: 99}, "load 99.0 > 8.0"},
		{"quota use at limit", g, with(func(r *Resources) { r.Quota, r.CPUUsed = 15, 12 }), ""},
		{"quota use over", g, with(func(r *Resources) { r.Quota, r.CPUUsed = 15, 13.1 }), "cpu 13.1 > 12.0 of 15"},
		{"quota ignores load", g, with(func(r *Resources) { r.Load1, r.Quota, r.CPUUsed = 99, 15, 1 }), ""},
		{"quota use unknown", g, with(func(r *Resources) { r.Load1, r.Quota, r.CPUUsed = 99, 15, -1 }), ""},
		{"quota check off", Gate{MinMemGB: 4}, with(func(r *Resources) { r.Quota, r.CPUUsed = 15, 15 }), ""},
		{"nothing known", g, Unknown, ""},
		{"zero gate", Gate{}, Resources{Load1: 99, CPUs: 1, IOWait: 99}, ""},
	} {
		if got := c.g.Hold(c.r); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if (LaunchHold{}).Text() != "" {
		t.Error("an empty record says the cap is reached")
	}
	if h := (LaunchHold{Checks: []string{"l1"}}); h.ChecksText("l1") != "" {
		t.Error("checks held with no reason")
	}
	if (Gate{}).On() || !(Gate{MaxIOWait: 1}).On() || !DefaultGate.On() {
		t.Error("On")
	}
}

func TestGateFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if g, err := GateFromEnv(env(nil)); err != nil || g != DefaultGate {
		t.Fatalf("unset: %+v %v", g, err)
	}
	if DefaultGate != (Gate{MaxLoad: 0.8, MinMemGB: 4, MinDiskGB: 5, MaxIOWait: 50}) {
		t.Fatalf("defaults %+v", DefaultGate)
	}
	g, err := GateFromEnv(env(map[string]string{"AK_LAUNCH_MAX_LOAD": " 1.5 ", "AK_LAUNCH_MIN_MEM_GB": "0",
		"AK_LAUNCH_MIN_DISK_GB": "20", "AK_LAUNCH_MAX_IOWAIT": "30"}))
	if err != nil || g != (Gate{MaxLoad: 1.5, MinDiskGB: 20, MaxIOWait: 30}) {
		t.Fatalf("set: %+v %v", g, err)
	}
	for _, v := range []string{"-1", "lots", "NaN", "Inf"} {
		g, err := GateFromEnv(env(map[string]string{"AK_LAUNCH_MIN_DISK_GB": v, "AK_LAUNCH_MAX_LOAD": "2"}))
		if want := fmt.Sprintf("AK_LAUNCH_MIN_DISK_GB: want a number, 0 or more, got %q", v); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %s", v, err, want)
		}
		if g.MinDiskGB != DefaultGate.MinDiskGB || g.MaxLoad != 2 {
			t.Errorf("%s: %+v", v, g)
		}
	}
	// Each variable is in the fingerprint at its default.
	for _, s := range GateSettings {
		found := false
		for _, f := range FingerprintSettings {
			found = found || f == s
		}
		if !found {
			t.Errorf("%s is not in the fingerprint", s.Name)
		}
	}
	if GateSettings[0].Default != "0.8" || GateSettings[3].Default != "50" {
		t.Fatalf("settings %+v", GateSettings)
	}
}

// gb is gib as an int64, so sizes past 2 GiB fit on 32-bit platforms.
const gb int64 = gib

// putter writes fake /proc, /sys and cgroup files under a test root.
func putter(t *testing.T, root string) func(name, body string) {
	return func(name, body string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// The reader takes the load, CPUs and MemAvailable from /proc and /sys,
// and the I/O wait over the last ioWindow of samples. It gives -1 for what
// it can't read.
func TestProcResources(t *testing.T) {
	root := t.TempDir()
	put := putter(t, root)
	put("proc/loadavg", "85.03 66.11 60.77 133/10652 2794711\n")
	put("sys/devices/system/cpu/online", "0-3,8-11,16\n")
	put("proc/meminfo", "MemTotal:       396222876 kB\nMemFree: 1 kB\nMemAvailable:    2097152 kB\n")
	put("proc/stat", "cpu  100 0 100 700 100 0 0 0 50 0\ncpu0 1 2 3\n")
	at := time.Unix(1000, 0)
	p := &procResources{root: root, dir: filepath.Join(root, "worktrees", "none"), now: func() time.Time { return at }}
	sample := func(secs int64, stat string) Resources {
		t.Helper()
		at = time.Unix(secs, 0)
		if stat != "" {
			put("proc/stat", stat)
		}
		p.Sample()
		return p.Read()
	}
	r := sample(1000, "")
	if r.Load1 != 85.03 || r.CPUs != 9 || r.MemAvail != 2*gib || r.IOWait != -1 || r.DiskFree <= 0 {
		t.Fatalf("first read %+v", r)
	}
	// 1000 more ticks of CPU time, 300 of them waiting on I/O.
	if r = sample(1002, "cpu  250 0 150 1200 400 0 0 0 99 99\n"); r.IOWait != 30 {
		t.Fatalf("second read %+v", r)
	}
	// The window still starts at the first sample.
	if r = sample(1004, "cpu  250 0 150 2200 400 0 0 0 99 99\n"); r.IOWait != 15 {
		t.Fatalf("third read %+v", r)
	}
	// 30s on, only the last ioWindow counts: from the sample at 1004, the
	// newest one at or before 1010, 1000 ticks with no I/O wait.
	if r = sample(1030, "cpu  250 0 150 3200 400 0 0 0 99 99\n"); r.IOWait != 0 {
		t.Fatalf("read past the window %+v (%d samples)", r, len(p.stats))
	}
	// An I/O wait count that went back starts the window over.
	if r = sample(1032, "cpu  250 0 150 4200 300 0 0 0 0 0\n"); r.IOWait != -1 {
		t.Fatalf("iowait went back, read %+v", r)
	}
	if r = sample(1034, "cpu  250 0 150 5100 400 0 0 0 0 0\n"); r.IOWait != 10 {
		t.Fatalf("read after the restart %+v", r)
	}
	// So do counters that went back (a reset), and an unreadable file.
	if r = sample(1036, "cpu  1 0 1 1 1 0 0 0\n"); r.IOWait != -1 {
		t.Fatalf("reset read %+v", r)
	}
	if r = sample(1038, "cpu  1 0 1 101 1 0 0 0\n"); r.IOWait != 0 {
		t.Fatalf("read after the reset %+v", r)
	}
	if r = sample(1040, "garbage\n"); r.IOWait != -1 {
		t.Fatalf("unreadable stat %+v", r)
	}
	// No time between samples says nothing.
	sample(1042, "cpu  1 0 1 101 1 0 0 0\n")
	if r = sample(1043, ""); r.IOWait != -1 {
		t.Fatalf("same counters read %+v", r)
	}
	for _, online := range []string{"", "x", "3-1", "1-x"} {
		put("sys/devices/system/cpu/online", online)
		if n := p.cpus(); n < 1 || online != "" && n == 9 {
			t.Errorf("online %q: %d cpus", online, n)
		}
	}
	for _, m := range []string{"MemAvailable: 12 MB\n", "MemAvailable:\n", "MemAvailable: x kB\n", "MemAvailable: -5 kB\n"} {
		put("proc/meminfo", m)
		if r = p.Read(); r.MemAvail != -1 {
			t.Fatalf("meminfo %q read as %d", m, r.MemAvail)
		}
	}

	// Nothing to read: the gate has nothing to go on but the cap.
	gone := &procResources{root: filepath.Join(root, "none"), dir: filepath.Join(root, "none"), now: time.Now}
	gone.Sample()
	if r := gone.Read(); r.Load1 != -1 || r.CPUs != 0 || r.MemAvail != -1 || r.IOWait != -1 || noDisk.Hold(r) != "" {
		t.Fatalf("unreadable /proc: %+v", r)
	}
	if existing(filepath.Join(root, "a", "b")) != root {
		t.Fatal("existing")
	}
}

// noDisk is DefaultGate without its disk check, which would judge the free
// space where the test's temp dir is.
var noDisk = func() Gate { g := DefaultGate; g.MinDiskGB = 0; return g }()

// In a cgroup v2 container the reader takes the lower of the machine's
// CPUs and the cgroup's quota, and the lower of MemAvailable and the room
// left under memory.max, counting the file page cache less shmem as free.
// A cgroup without a limit, or files it can't read, leave the /proc values.
func TestCgroupResources(t *testing.T) {
	root := t.TempDir()
	put := putter(t, root)
	put("proc/loadavg", "20.0 20.0 20.0 1/1 1\n")
	put("sys/devices/system/cpu/online", "0-95\n")
	put("proc/meminfo", fmt.Sprintf("MemAvailable: %d kB\n", 268<<20))
	put("proc/self/cgroup", "0::/kernel\n")
	cg := "sys/fs/cgroup/kernel/"
	put(cg+"cpu.max", "1500000 100000\n")
	put(cg+"memory.max", fmt.Sprint(56*gb))
	put(cg+"memory.current", fmt.Sprint(50*gb))
	put(cg+"memory.stat", fmt.Sprintf("anon 1\ninactive_file %d\nactive_file 0\nshmem 0\n", 4*gb))
	at := time.Unix(1000, 0)
	p := &procResources{root: root, dir: root, now: func() time.Time { return at }}
	read := func() Resources { t.Helper(); return p.Read() }
	use := func(secs int64, stat string) Resources {
		t.Helper()
		at = time.Unix(secs, 0)
		put(cg+"cpu.stat", stat)
		p.Sample()
		return p.Read()
	}
	r := read()
	if r.CPUs != 96 || r.Quota != 15 || r.CPUUsed != -1 || r.MemAvail != 10*gib {
		t.Fatalf("cgroup limits: %+v", r)
	}
	// Under a quota the machine's load says nothing about this cgroup's
	// CPUs, so it isn't judged.
	if h := noDisk.Hold(r); h != "" {
		t.Fatalf("hold %q with no CPU use known", h)
	}
	if r = use(1000, "usage_usec 0\nuser_usec 0\n"); r.CPUUsed != -1 {
		t.Fatalf("one sample: %+v", r)
	}
	// 26 CPU-seconds in 2 seconds: 13 CPUs.
	if r = use(1002, "user_usec 1\nusage_usec 26000000\n"); r.CPUUsed != 13 {
		t.Fatalf("cpu used %+v", r)
	}
	if h := noDisk.Hold(r); h != "cpu 13.0 > 12.0 of 15" {
		t.Fatalf("hold %q", h)
	}
	// Over the window from 1000 to 1004, 48 CPU-seconds is 12, at the limit.
	if r = use(1004, "usage_usec 48000000\n"); r.CPUUsed != 12 || noDisk.Hold(r) != "" {
		t.Fatalf("at the limit: %+v %q", r, noDisk.Hold(r))
	}
	// 30s on, only the last ioWindow counts: from the sample at 1004, the
	// newest one at or before 1010, 26 seconds with no use.
	if r = use(1030, "usage_usec 48000000\n"); r.CPUUsed != 0 {
		t.Fatalf("past the window: %+v (%d samples)", r, len(p.usage))
	}
	// A count that went back, or a cpu.stat without it, starts over.
	if r = use(1032, "usage_usec 1\n"); r.CPUUsed != -1 {
		t.Fatalf("went back: %+v", r)
	}
	if r = use(1034, "usage_usec 2000001\n"); r.CPUUsed != 1 {
		t.Fatalf("after the restart: %+v", r)
	}
	if r = use(1036, "user_usec 5\n"); r.CPUUsed != -1 {
		t.Fatalf("no usage_usec: %+v", r)
	}
	if r = use(1038, "usage_usec x\n"); r.CPUUsed != -1 {
		t.Fatalf("bad usage_usec: %+v", r)
	}
	use(1040, "usage_usec 10\n")
	if r = use(1040, "usage_usec 10\n"); r.CPUUsed != -1 {
		t.Fatalf("no time between samples: %+v", r)
	}
	put(cg+"cpu.max", "150000 100000\n")
	use(1042, "usage_usec 0\n")
	if r = use(1044, "usage_usec 4000000\n"); r.Quota != 1.5 || noDisk.Hold(r) != "cpu 2.0 > 1.2 of 1.5" {
		t.Fatalf("a fractional quota: %+v %q", r, noDisk.Hold(r))
	}
	// A quota above the machine's CPUs is held to them. Only this cgroup's
	// own cpu.max counts, not a parent's.
	put(cg+"cpu.max", "20000000 100000\n")
	use(1046, "usage_usec 0\n")
	if r = use(1048, "usage_usec 160000000\n"); r.Quota != 96 || noDisk.Hold(r) != "cpu 80.0 > 76.8 of 96" {
		t.Fatalf("a quota over the CPUs: %+v %q", r, noDisk.Hold(r))
	}
	// With no quota the machine's load counts, against its online CPUs.
	put("proc/loadavg", "80.0 1 1 1/1 1\n")
	for _, max := range []string{"max 100000", "x 100000", "0 100000", "100000 0", "100000"} {
		put(cg+"cpu.max", max)
		if r := read(); r.CPUs != 96 || r.Quota != 0 || r.CPUUsed != -1 || noDisk.Hold(r) != "load 80.0 > 76.8" {
			t.Errorf("cpu.max %q: %+v %q", max, r, noDisk.Hold(r))
		}
	}
	put("proc/loadavg", "20.0 20.0 20.0 1/1 1\n")
	// Active page cache can be dropped too: 50 GiB in use with 41 GiB of
	// active and 4 GiB of inactive file pages is 5 GiB used, 51 GiB of room.
	put(cg+"memory.stat", fmt.Sprintf("active_file %d\ninactive_file %d\nshmem 0\n", 41*gb, 4*gb))
	if r := read(); r.MemAvail != 51*gb {
		t.Fatalf("large active_file: %+v", r)
	}
	// shmem sits in the file lists but can't be dropped: with 40 GiB of
	// it, 45 GiB is in use and 11 GiB is room.
	put(cg+"memory.stat", fmt.Sprintf("active_file %d\ninactive_file %d\nshmem %d\n", 41*gb, 4*gb, 40*gb))
	if r := read(); r.MemAvail != 11*gb {
		t.Fatalf("large shmem: %+v", r)
	}
	// shmem over the file pages leaves no cache to count.
	put(cg+"memory.stat", fmt.Sprintf("active_file 0\ninactive_file %d\nshmem %d\n", 1*gb, 2*gb))
	if r := read(); r.MemAvail != 6*gb {
		t.Fatalf("shmem over cache: %+v", r)
	}
	// Page cache over what's in use leaves the whole limit.
	put(cg+"memory.stat", fmt.Sprintf("active_file 0\ninactive_file %d\nshmem 0\n", 60*gb))
	if r := read(); r.MemAvail != 56*gib {
		t.Fatalf("cache over use: %+v", r)
	}
	// Use over the limit leaves nothing.
	put(cg+"memory.stat", "active_file 0\ninactive_file 0\nshmem 0\n")
	put(cg+"memory.current", fmt.Sprint(57*gb))
	if r := read(); r.MemAvail != 0 {
		t.Fatalf("use over the limit: %+v", r)
	}
	// More room under the limit than the machine has leaves MemAvailable.
	put(cg+"memory.max", fmt.Sprint(1024*gb))
	put(cg+"memory.current", fmt.Sprint(1*gb))
	if r := read(); r.MemAvail != 268*gib {
		t.Fatalf("a roomy limit: %+v", r)
	}
	// The cgroup's room counts even when MemAvailable can't be read.
	put("proc/meminfo", "")
	if r := read(); r.MemAvail != 1023*gib {
		t.Fatalf("no meminfo: %+v", r)
	}
	put("proc/meminfo", fmt.Sprintf("MemAvailable: %d kB\n", 268<<20))
	for name, body := range map[string]string{"memory.max": "max", "memory.current": "x", "memory.stat": "anon 1\n"} {
		old, _ := p.read(cg + name)
		put(cg+name, body)
		if r := read(); r.MemAvail != 268*gib {
			t.Errorf("%s %q: %+v", name, body, r)
		}
		put(cg+name, old)
	}
	// Each of the three counts is needed: a missing one leaves MemAvailable.
	put(cg+"memory.max", fmt.Sprint(56*gb))
	put(cg+"memory.current", fmt.Sprint(50*gb))
	full := fmt.Sprintf("active_file %d\ninactive_file %d\nshmem 0\n", 41*gb, 4*gb)
	for _, drop := range []string{"active_file", "inactive_file", "shmem"} {
		var lines []string
		for _, l := range strings.Split(full, "\n") {
			if !strings.HasPrefix(l, drop+" ") {
				lines = append(lines, l)
			}
		}
		put(cg+"memory.stat", strings.Join(lines, "\n"))
		if r := read(); r.MemAvail != 268*gib {
			t.Errorf("memory.stat without %s: %+v", drop, r)
		}
	}
	// Missing memory.max or memory.current leaves MemAvailable too.
	put(cg+"memory.stat", full)
	if r := read(); r.MemAvail != 51*gb {
		t.Fatalf("full stat: %+v", r)
	}
	for _, name := range []string{"memory.max", "memory.current"} {
		old, _ := p.read(cg + name)
		os.Remove(filepath.Join(root, cg+name))
		if r := read(); r.MemAvail != 268*gib {
			t.Errorf("no %s: %+v", name, r)
		}
		put(cg+name, old)
	}
	os.Remove(filepath.Join(root, cg+"memory.stat"))
	if r := read(); r.MemAvail != 268*gib {
		t.Errorf("no memory.stat: %+v", r)
	}
	// Outside a cgroup v2 hierarchy, only /proc counts.
	for _, c := range []string{"1:cpu:/kernel\n", ""} {
		put("proc/self/cgroup", c)
		if r := read(); r.CPUs != 96 || r.Quota != 0 || r.MemAvail != 268*gib {
			t.Errorf("cgroup %q: %+v", c, r)
		}
	}
	os.Remove(filepath.Join(root, "proc/self/cgroup"))
	if r := read(); r.CPUs != 96 || r.Quota != 0 || r.MemAvail != 268*gib {
		t.Errorf("no /proc/self/cgroup: %+v", r)
	}
	// The root cgroup's files sit right under /sys/fs/cgroup.
	put("proc/self/cgroup", "0::/\n")
	put("sys/fs/cgroup/cpu.max", "400000 100000\n")
	if r := read(); r.Quota != 4 {
		t.Errorf("root cgroup: %+v", r)
	}
}

// fakeRes is a host whose sample a test sets, counting reads and samples.
type fakeRes struct {
	mu             sync.Mutex
	r              Resources
	reads, samples int
}

func (f *fakeRes) Read() Resources {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.r
}

func (f *fakeRes) Sample() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.samples++
}

func (f *fakeRes) set(load float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.r = Resources{Load1: load, CPUs: 4, MemAvail: -1, DiskFree: -1, IOWait: -1}
}

func (f *fakeRes) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

func gateEnvCaps(t *testing.T, caps adapter.Caps, maxLive int, tweak func(*Config)) (*env, *fakeRes) {
	res := &fakeRes{}
	res.set(1)
	e := newEnv(t, caps, func(c *Config) {
		c.MaxLive, c.Gate, c.Resources = maxLive, Gate{MaxLoad: 0.5}, res
		// The stub's runs send no hooks, and these tests move the clock on
		// by GateSettle at a time.
		c.LaunchGrace = 1 << 30
		if tweak != nil {
			tweak(c)
		}
	})
	return e, res
}

func gateEnv(t *testing.T, maxLive int, tweak func(*Config)) (*env, *fakeRes) {
	return gateEnvCaps(t, hooked, maxLive, tweak)
}

// settle moves the clock past GateSettle, so the gate lets one more start
// through.
func (e *env) settle() { e.clk.Add(GateSettle) }

func (e *env) hold() LaunchHold {
	e.t.Helper()
	h, known, err := ReadLaunchHold(e.sv.S.DB)
	if err != nil || !known {
		e.t.Fatalf("launch hold %+v known %v: %v", h, known, err)
	}
	return h
}

func (e *env) view(id string) LaneView {
	e.t.Helper()
	views, err := Status(e.sv.S, e.clk.Now(), DefaultBusyStale)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, v := range views {
		if v.ID == id {
			return v
		}
	}
	e.t.Fatalf("no lane %s", id)
	return LaneView{}
}

func (e *env) checking(id string) bool {
	e.sv.checksMu.Lock()
	defer e.sv.checksMu.Unlock()
	return e.sv.checks[id] != nil
}

// A busy host holds queued lanes back below the cap, but never the first,
// and the cap still holds once the host has room. The host is read at most
// once a tick, and not at all while the cap holds. It is sampled each
// tick while the gate is on.
func TestLaunchGate(t *testing.T) {
	parallelForgeTest(t)
	e, res := gateEnv(t, 3, nil)
	res.set(4) // 4 on 4 CPUs, over the 2.0 the gate allows
	ids := []string{e.submit("a"), e.submit("b"), e.submit("c")}
	e.tick()
	e.launches(1)
	if n := res.count(); n != 1 {
		t.Fatalf("%d host reads in one tick, want 1", n)
	}
	if h := e.hold(); h.Live != 1 || h.Max != 3 || h.Held != "load 4.0 > 2.0" || h.Text() != "held: load 4.0 > 2.0" {
		t.Fatalf("hold %+v", h)
	}
	var queued []string
	for _, id := range ids {
		if e.lane(id).State == "queued" {
			queued = append(queued, id)
		}
	}
	if len(queued) != 2 {
		t.Fatalf("queued %v", queued)
	}
	if v := e.view(queued[0]); v.Activity != "held: load 4.0 > 2.0" || v.LaunchHold != v.Activity || !v.LaunchKnown {
		t.Fatalf("view %+v", v)
	}

	res.set(2) // at the limit
	for i := 0; i < 2; i++ {
		e.settle()
		e.tick()
	}
	e.launches(3)
	if n := res.count(); n != 3 {
		t.Fatalf("%d host reads after three ticks, want 3", n)
	}
	if h := e.hold(); h.Live != 3 || h.Held != "" || h.Text() != "cap reached (3/3 live)" {
		t.Fatalf("hold %+v", h)
	}
	d := e.submit("d")
	e.settle()
	e.tick()
	e.launches(3)
	if n := res.count(); n != 3 {
		t.Fatalf("the host was read while the cap held: %d reads", n)
	}
	if v := e.view(d); v.Activity != "cap reached (3/3 live)" || v.LaunchHold != v.Activity {
		t.Fatalf("view %+v", v)
	}
	samples := func() int { res.mu.Lock(); defer res.mu.Unlock(); return res.samples }
	before := samples()
	e.tickOnce()
	e.tickOnce()
	if n := samples() - before; n != 2 {
		t.Fatalf("%d samples in two ticks, want 2", n)
	}
}

// Open samples the host once, so the first tick has an I/O wait, and a
// supervisor with the gate off never samples it.
func TestGateSamplesFromOpen(t *testing.T) {
	_, res := gateEnv(t, 3, nil)
	if res.samples != 1 {
		t.Fatalf("%d samples at Open, want 1", res.samples)
	}
	off := &fakeRes{}
	e := newEnv(t, hooked, func(c *Config) { c.Resources = off })
	e.tickOnce()
	if off.samples != 0 || off.reads != 0 {
		t.Fatalf("gate off: %d samples, %d reads", off.samples, off.reads)
	}
}

// A burst of lanes on a host with room starts one at a time, a GateSettle
// apart, so each start can show in the load before the next. The first,
// with nothing running, starts at once.
func TestLaunchGateSettles(t *testing.T) {
	parallelForgeTest(t)
	e, _ := gateEnv(t, 20, nil)
	var ids []string
	for i := 0; i < 10; i++ {
		ids = append(ids, e.submit(fmt.Sprintf("task %d", i)))
	}
	e.tick()
	e.launches(1)
	e.tick()
	e.launches(1)
	if h := e.hold(); h.Text() != "held: "+Settling {
		t.Fatalf("hold %+v", h)
	}
	for _, id := range ids {
		if l := e.lane(id); l.State == "queued" {
			if v := e.view(id); v.Activity != "held: settling after the last start (one per 45s)" {
				t.Fatalf("view %+v", v)
			}
			break
		}
	}
	e.clk.Add(GateSettle - 1)
	e.tick()
	e.launches(1)
	for n := 2; n <= 10; n++ {
		e.clk.Add(1)
		e.tick()
		e.launches(n)
		e.clk.Add(GateSettle - 1)
		e.tick()
		e.launches(n)
	}
	if h := e.hold(); h.Held != "" || h.Live != 10 {
		t.Fatalf("hold %+v", h)
	}
}

// With the gate off, a burst starts at once.
func TestLaunchGateOffNoSettle(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, func(c *Config) { c.MaxLive = 5 })
	for i := 0; i < 5; i++ {
		e.submit(fmt.Sprintf("task %d", i))
	}
	e.tick()
	e.launches(5)
	if e.sv.lastStart != 0 {
		t.Fatalf("lastStart %d with the gate off", e.sv.lastStart)
	}
}

// With nothing running the gate lets a lane start however busy the host,
// and with /proc unreadable only the cap holds.
func TestLaunchGateFallsBackToCap(t *testing.T) {
	parallelForgeTest(t)
	e, res := gateEnv(t, 2, nil)
	res.mu.Lock()
	res.r = Unknown
	res.mu.Unlock()
	a, b, c := e.submit("a"), e.submit("b"), e.submit("c")
	e.tick()
	e.settle()
	e.tick()
	e.launches(2)
	if h := e.hold(); h.Held != "" || h.Live != 2 || h.Text() != "cap reached (2/2 live)" {
		t.Fatalf("hold %+v", h)
	}
	for _, id := range []string{a, b, c} {
		if l := e.lane(id); l.State == "queued" {
			if v := e.view(id); v.Activity != "cap reached (2/2 live)" {
				t.Fatalf("view %+v", v)
			}
		}
	}
}

// A lane whose worktree is being made already holds its slot, so the gate
// doesn't stop it launching once the worktree is ready.
func TestLaunchGateSparesPreparedLane(t *testing.T) {
	e, res := gateEnv(t, 3, func(c *Config) { c.PrepWait = 10 * time.Millisecond })
	release := e.release()
	e.sv.beforePrep = func(ctx context.Context, _ string) {
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	res.set(40)
	a, b := e.submitQueued("a"), e.submitQueued("b")
	e.tick()
	e.launches(0)
	if e.sv.preps[a] == nil {
		a, b = b, a // either may go first
	}
	if e.sv.preps[a] == nil || e.sv.preps[b] != nil || len(e.sv.preps) != 1 {
		t.Fatalf("preps %v, want one", e.sv.preps)
	}
	if v := e.view(b); v.Activity != "held: load 40.0 > 2.0" {
		t.Fatalf("view %+v", v)
	}
	e.unblock(release)
	<-e.sv.preps[a].done
	e.tick()
	e.launches(1)
	e.want(a, "running")
	e.want(b, "queued")
}

// A judge has a deadline, so the gate lets it launch on a busy host while
// another lane runs.
func TestLaunchGateSparesJudge(t *testing.T) {
	parallelForgeTest(t)
	e, res := gateEnvCaps(t, judgeCaps, 5, nil)
	e.judgeTiers(map[string][]string{ClassWorkerQuestion: {"rule", "strong"}})
	id, busy := e.submit("task"), e.submit("busy")
	e.tick()
	e.settle()
	e.tick()
	e.launches(2)
	var r1 *stub.Run
	for _, r := range e.ad.Launches() {
		e.hook(r, adapter.HookBusy)
		if r.Spec.LaneID == id {
			r1 = r
		}
	}
	res.set(40)
	other := e.submit("other")
	e.declare(r1, worker.Declaration{Kind: worker.NeedsDecision, Question: "Which API?", Options: []string{"v1", "v2"}})
	e.tick()
	e.tick()
	e.want(id, "parked/decision")
	// busy still runs, so the judge isn't the ungated first start.
	if l := e.want(busy, "running"); e.run(l.CurrentRunID).Phase == store.PhaseExited {
		t.Fatal("lane busy's run ended")
	}
	if e.judgeRun(id+"-j1") == nil {
		t.Fatal("the judge didn't launch on a busy host")
	}
	e.want(other, "queued")
	if v := e.view(other); v.Activity != "held: load 40.0 > 2.0" {
		t.Fatalf("view %+v", v)
	}
}

// A queued lane that launch left waiting on its own run or skills says so,
// not that it starts on the next pass.
func TestLaunchHoldLaneWaits(t *testing.T) {
	h := LaunchHold{Live: 1, Max: 3, Waits: map[string]string{"l1": "waiting for its run #2 to end"}}
	if h.LaneText("l1") != "waiting for its run #2 to end" || h.LaneText("l2") != "" {
		t.Fatalf("lane texts %q %q", h.LaneText("l1"), h.LaneText("l2"))
	}
	h.Live = 3
	if h.LaneText("l1") != "waiting for its run #2 to end" || h.LaneText("l2") != "cap reached (3/3 live)" {
		t.Fatalf("lane texts %q %q", h.LaneText("l1"), h.LaneText("l2"))
	}
}

// launch records why it left a lane queued when its last run hasn't ended,
// and keeps that wait under the gate or the cap only while the run lasts.
func TestLaunchRecordsRunWait(t *testing.T) {
	parallelForgeTest(t)
	e, res := gateEnv(t, 3, nil)
	// Lane b's run keeps the host busy, so the gate still applies once
	// lane a's run ends.
	id, other := e.submitQueued("a"), e.submitQueued("b")
	runs := map[string]*store.Run{}
	err := e.sv.S.Tx(func(tx *sql.Tx) error {
		for _, lid := range []string{id, other} {
			l := e.lane(lid)
			r := &store.Run{LaneID: lid, Incarnation: 1, Token: "t" + lid, Phase: store.PhaseLaunching, StartedAt: e.clk.Now()}
			if err := store.InsertRun(tx, r); err != nil {
				return err
			}
			runs[lid] = r
			l.CurrentRunID = r.ID
			if err := store.SaveLane(tx, l, e.clk.Now()); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	e.tick()
	e.launches(0)
	const wait = "waiting for its run #1 to end"
	if v := e.view(id); v.Activity != wait {
		t.Fatalf("view %+v, hold %+v", v, e.hold())
	}
	// The gate holding the lane doesn't hide its own wait.
	res.set(40)
	e.tick()
	if h := e.hold(); h.Held != "load 40.0 > 2.0" {
		t.Fatalf("hold %+v", h)
	}
	if v := e.view(id); v.Activity != wait {
		t.Fatalf("held by the gate: %+v, hold %+v", v, e.hold())
	}
	// Nor does the cap.
	e.sv.cfg.MaxLive = 2
	e.tick()
	if h := e.hold(); h.Text() != "cap reached (2/2 live)" {
		t.Fatalf("hold %+v", h)
	}
	if v := e.view(id); v.Activity != wait {
		t.Fatalf("held by the cap: %+v, hold %+v", v, e.hold())
	}
	// Once the run ends, the gate is what holds the lane.
	e.sv.cfg.MaxLive = 3
	r := runs[id]
	r.Phase, r.EndedAt = store.PhaseExited, e.clk.Now()
	if err := store.SaveRun(e.sv.S.DB, r); err != nil {
		t.Fatal(err)
	}
	e.tick()
	e.launches(0)
	if v := e.view(id); v.Activity != "held: load 40.0 > 2.0" {
		t.Fatalf("after its run ended: %+v, hold %+v", v, e.hold())
	}
}

// launch records why it left a lane queued while its skills pack clones,
// and keeps that wait under the gate only while the clone runs.
func TestLaunchRecordsSkillsWait(t *testing.T) {
	parallelForgeTest(t)
	e, res := gateEnvCaps(t, skilled, 5, nil)
	ids, _ := e.lostClone(1)
	id := ids[0]
	// Lane busy launches with no pack, while lane id needs its pack back.
	if _, _, err := skills.Unpin(e.sv.S.DB); err != nil {
		t.Fatal(err)
	}
	release := e.release()
	e.sv.beforeClone = func(ctx context.Context) {
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	if _, err := Send(e.sv.S, e.clk.Now(), CmdRetry, id, Command{}); err != nil {
		t.Fatal(err)
	}
	busy := e.submit("busy")
	e.settle()
	e.tickOnce()
	e.tickOnce()
	r := e.launches(2)
	if r.Spec.LaneID != busy {
		t.Fatalf("launched %s", r.Spec.LaneID)
	}
	e.hook(r, adapter.HookBusy)
	if v := e.view(id); !strings.HasPrefix(v.Activity, "waiting for its skills pack ") ||
		!strings.HasSuffix(v.Activity, " to clone") {
		t.Fatalf("view %+v, hold %+v", v, e.hold())
	}
	wait := e.view(id).Activity
	// The gate holding the lane doesn't hide its own wait.
	res.set(40)
	e.tickOnce()
	if v := e.view(id); v.Activity != wait {
		t.Fatalf("held by the gate: %+v, hold %+v", v, e.hold())
	}
	// Once the clone ends, the gate is what holds the lane.
	e.unblock(release)
	e.waitClones()
	e.tickOnce()
	e.launches(2)
	if v := e.view(id); v.Activity != "held: load 40.0 > 2.0" {
		t.Fatalf("after its clone ended: %+v, hold %+v", v, e.hold())
	}
}

// A pass that a shutdown cut short records nothing, since it didn't get
// to see what holds the lanes.
func TestLaunchHoldNotNotedOnShutdown(t *testing.T) {
	parallelForgeTest(t)
	e, _ := gateEnv(t, 3, nil)
	e.submitQueued("a")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e.sv.ctx = ctx
	if err := e.sv.launchQueued(); err != nil {
		t.Fatal(err)
	}
	e.sv.ctx = nil
	if h, known, err := ReadLaunchHold(e.sv.S.DB); known || err != nil {
		t.Fatalf("a cut-short pass recorded %+v (%v)", h, err)
	}
	e.launches(0)
}

// A queued lane in backoff and a verifying lane past its checks don't take
// the launch hold's words.
func TestNoteQueuedGuards(t *testing.T) {
	parallelForgeTest(t)
	e := newEnv(t, hooked, nil)
	id := e.submitQueued("a")
	b, _ := json.Marshal(LaunchHold{Live: 3, Max: 3, Checks: []string{id}, ChecksHeld: "load 9.0 > 2.0"})
	if err := store.SetMeta(e.sv.S.DB, store.LaunchHoldMeta, fmt.Sprintf("%d:%s", e.sv.epoch, b)); err != nil {
		t.Fatal(err)
	}
	now := e.clk.Now()
	v := LaneView{Lane: store.Lane{ID: id, State: "queued", NotBefore: now + 60}}
	if err := v.NoteQueued(e.sv.S.DB, now); err != nil || v.LaunchHold != "" || v.Activity != "" {
		t.Fatalf("lane in backoff: %+v %v", v, err)
	}
	v = LaneView{Lane: store.Lane{ID: id, State: "queued", NotBefore: now}}
	if err := v.NoteQueued(e.sv.S.DB, now); err != nil || v.LaunchHold != "cap reached (3/3 live)" {
		t.Fatalf("lane due now: %+v %v", v, err)
	}
	v = LaneView{Lane: store.Lane{ID: id, State: "verifying", VerifyStep: StepReview}, Activity: "in review"}
	if err := v.NoteQueued(e.sv.S.DB, now); err != nil || v.LaunchHold != "" || v.Activity != "in review" {
		t.Fatalf("lane in review: %+v %v", v, err)
	}
	v = LaneView{Lane: store.Lane{ID: id, State: "verifying", VerifyStep: StepChecks}, Activity: "running checks"}
	if err := v.NoteQueued(e.sv.S.DB, now); err != nil || v.Activity != "checks held: load 9.0 > 2.0" {
		t.Fatalf("lane at checks: %+v %v", v, err)
	}
}

// A verifying lane's worker has ended, so it holds no launch slot, but its
// checks load the host. The gate holds them back while anything else runs,
// and the lane says so.
func TestChecksGate(t *testing.T) {
	parallelForgeTest(t)
	e, res := gateEnv(t, 3, nil)
	e.repoChecks(devlane.RepoConfig{Checks: []string{"true"}})
	a, b := e.submit("a"), e.submit("b")
	e.tick()
	e.settle()
	e.tick()
	e.launches(2)
	ra := e.ad.Launches()[0]
	if ra.Spec.LaneID != a {
		ra = e.ad.Launches()[1]
	}
	res.set(40)
	e.commit(ra, "a.txt")
	e.declare(ra, worker.Declaration{Kind: worker.Complete})
	e.tick()
	e.tick()
	e.want(a, "verifying")
	unended, err := store.UnendedRuns(e.sv.S.DB)
	if err != nil || len(unended) != 1 || unended[0].LaneID != b {
		t.Fatalf("unended runs %+v: %v", unended, err)
	}
	if e.checking(a) {
		t.Fatal("checks started on a busy host while lane b runs")
	}
	h := e.hold()
	if h.ChecksText(a) != "checks held: load 40.0 > 2.0" || h.ChecksText(b) != "" {
		t.Fatalf("hold %+v", h)
	}
	if v := e.view(a); v.Activity != "checks held: load 40.0 > 2.0" || v.LaunchHold != v.Activity {
		t.Fatalf("view %+v", v)
	}
	if v := e.view(b); v.LaunchHold != "" {
		t.Fatalf("running lane's view %+v", v)
	}

	res.set(1)
	e.settle()
	e.tick()
	if !e.checking(a) {
		t.Fatal("checks didn't start once the host had room")
	}
	if h := e.hold(); h.ChecksText(a) != "" {
		t.Fatalf("hold %+v", h)
	}
	if v := e.view(a); v.Activity != "running checks" {
		t.Fatalf("view %+v", v)
	}
	// Starting the checks opened a settle window, like a launch.
	c := e.submit("c")
	e.tick()
	if v := e.view(c); v.Activity != "held: "+Settling {
		t.Fatalf("lane after the checks started: %+v", v)
	}
	e.waitChecks()
}

// A worktree being made counts as busy for the checks gate too.
func TestChecksGateCountsPreps(t *testing.T) {
	e, res := gateEnv(t, 3, nil)
	e.repoChecks(devlane.RepoConfig{Checks: []string{"true"}})
	a := e.submit("a")
	e.tick()
	ra := e.launches(1)
	e.sv.cfg.PrepWait = 10 * time.Millisecond
	release := e.release()
	e.sv.beforePrep = func(ctx context.Context, _ string) {
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	e.settle()
	b := e.submitQueued("b")
	e.tick()
	if e.sv.preps[b] == nil {
		t.Fatalf("b isn't being prepared: %v", e.sv.preps)
	}
	res.set(40)
	e.commit(ra, "a.txt")
	e.declare(ra, worker.Declaration{Kind: worker.Complete})
	e.settle()
	for i := 0; i < 3 && e.lane(a).State == "running"; i++ {
		e.tick()
	}
	e.tick()
	e.want(a, "verifying")
	if e.checking(a) {
		t.Fatal("checks started on a busy host while b's worktree is made")
	}
	if h := e.hold(); h.ChecksText(a) != "checks held: load 40.0 > 2.0" {
		t.Fatalf("hold %+v", h)
	}
	e.unblock(release)
	<-e.sv.preps[b].done
}

// With nothing else running, one lane's checks start however busy the
// host, and the next lane's wait. Running checks then hold back a queued
// lane too, though they take no slot.
func TestChecksGateFirstFree(t *testing.T) {
	parallelForgeTest(t)
	e, res := gateEnv(t, 3, nil)
	release := filepath.Join(e.tmp, "release")
	e.repoChecks(devlane.RepoConfig{Checks: []string{"until [ -e " + release + " ]; do sleep 0.01; done"}})
	t.Cleanup(func() { os.WriteFile(release, nil, 0o644) })
	ids := []string{e.submit("a"), e.submit("b")}
	e.tick()
	e.settle()
	e.tick()
	e.launches(2)
	res.set(40)
	for _, r := range e.ad.Launches() {
		e.commit(r, r.Spec.LaneID+".txt")
		e.declare(r, worker.Declaration{Kind: worker.Complete})
	}
	e.settle()
	for i := 0; i < 5 && (e.lane(ids[0]).State == "running" || e.lane(ids[1]).State == "running"); i++ {
		e.tick()
	}
	e.tick()
	e.sv.checksMu.Lock()
	n := len(e.sv.checks)
	e.sv.checksMu.Unlock()
	if n != 1 {
		t.Fatalf("%d lanes' checks started on a busy host, want the first only: %+v", n, e.hold())
	}
	if h := e.hold(); len(h.Checks) != 1 || h.ChecksHeld != "load 40.0 > 2.0" {
		t.Fatalf("hold %+v", h)
	}
	c := e.submit("c")
	e.settle()
	e.tick()
	e.want(c, "queued")
	if v := e.view(c); v.Activity != "held: load 40.0 > 2.0" {
		t.Fatalf("view %+v", v)
	}
	if err := os.WriteFile(release, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	e.waitChecks()
}

// Checks wait out GateSettle after a launch like another launch would.
func TestChecksGateSettles(t *testing.T) {
	parallelForgeTest(t)
	e, _ := gateEnv(t, 3, nil)
	release := filepath.Join(e.tmp, "release")
	e.repoChecks(devlane.RepoConfig{Checks: []string{"until [ -e " + release + " ]; do sleep 0.01; done"}})
	t.Cleanup(func() { os.WriteFile(release, nil, 0o644) })
	a, b := e.submit("a"), e.submit("b")
	e.tick()
	e.settle()
	e.tick()
	e.launches(2)
	ra := e.ad.Launches()[0]
	if ra.Spec.LaneID != a {
		ra = e.ad.Launches()[1]
	}
	e.commit(ra, "a.txt")
	e.declare(ra, worker.Declaration{Kind: worker.Complete})
	for i := 0; i < 3 && e.lane(a).State == "running"; i++ {
		e.tick()
	}
	e.want(a, "verifying")
	if e.checking(a) {
		t.Fatal("checks started inside the settle window")
	}
	if h := e.hold(); h.ChecksText(a) != "checks held: "+Settling {
		t.Fatalf("hold %+v", h)
	}
	e.settle()
	e.tick()
	if !e.checking(a) {
		t.Fatalf("checks didn't start after the window: %+v", e.hold())
	}
	e.want(b, "running")
	os.WriteFile(release, nil, 0o644)
	e.waitChecks()
}

// The window keeps the newest sample at or before its start, so a sample
// exactly ioWindow old still counts.
func TestTrimWindow(t *testing.T) {
	at := func(s int64) time.Time { return time.Unix(s, 0) }
	got := trim([]time.Time{at(0), at(10), at(20), at(30)}, func(t time.Time) time.Time { return t }, at(30))
	if len(got) != 3 || !got[0].Equal(at(10)) {
		t.Fatalf("window %v, want it to start at 10", got)
	}
	got = trim([]time.Time{at(5)}, func(t time.Time) time.Time { return t }, at(100))
	if len(got) != 1 {
		t.Fatalf("window %v, want the one sample kept", got)
	}
}

// A lane's skills wait lasts while a clone it waits on runs, and no other.
func TestCloning(t *testing.T) {
	ended := make(chan struct{})
	close(ended)
	sv := &Supervisor{skillsJobs: map[skills.Pin]*skillsJob{
		{Repo: "r", Tag: "a"}: {lanes: map[string]bool{"l1": true}, done: make(chan struct{})},
		{Repo: "r", Tag: "b"}: {lanes: map[string]bool{"l2": true}, done: ended},
	}}
	if !sv.cloning("l1") || sv.cloning("l2") || sv.cloning("l3") {
		t.Fatalf("cloning l1 %v, l2 %v, l3 %v", sv.cloning("l1"), sv.cloning("l2"), sv.cloning("l3"))
	}
}
