package supervisor

import (
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/contain"
	"github.com/venkatsowrirajan/agent-kernel/internal/goenv"
	"github.com/venkatsowrirajan/agent-kernel/internal/housekeep"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
)

// Fingerprint is what a supervisor took from its start that it keeps for
// its whole life: its own build and the settings in FingerprintSettings.
// The supervisor records it in AK_HOME at start, and check_setup compares
// it with what a supervisor started now would get, to say when the running
// one is out of date. It holds no secret: GH_CONFIG_DIR and AK_NOTIFY_CMD are kept
// only as hashes, and AK_PASS_ENV as the names it lists, never their values.
type Fingerprint struct {
	// Bin is the resolved ak executable, and Build its vcs revision (with
	// "+dirty" and a hash of the binary for uncommitted changes), or a hash
	// of the plugin launcher's ak.stamp when the binary carries none. Build
	// is "" when neither is known.
	Bin   string `json:"bin"`
	Build string `json:"build,omitempty"`
	// Env holds each setting by its variable's name, as the supervisor took
	// it, from the variable or from the flag that overrides it. A setting at
	// its default is left out.
	Env map[string]string `json:"env,omitempty"`
	// Flags names the settings that came from a flag. A restart by the same
	// command passes the same flag, so the caller's environment doesn't
	// decide them.
	Flags []string `json:"flags,omitempty"`
	// Managed is set on what a supervisor started now would get, not
	// recorded: whether it would run the plugin's newest build in
	// $AK_HOME/bin, the one `ak supervise -restart` moves onto.
	Managed  bool   `json:"-"`
	PID      int    `json:"pid"`
	PIDStart string `json:"pid_start"`
}

// Setting is one setting a fingerprint keeps, by its variable's name.
// Hashed ones are kept only as a hash of their value.
type Setting struct {
	Name, Default string
	Hashed        bool
}

// FingerprintSettings are the settings a supervisor reads once at start and
// keeps, in the order check_setup reports them. Flag-only settings, such as
// -interval and the timeouts, are not among them.
var FingerprintSettings = []Setting{
	{Name: "AK_SESSION_BACKEND", Default: "tmux"},
	{Name: "AK_HARNESS", Default: "claude-code"},
	{Name: "AK_ALLOW_UNVERIFIED"},
	{Name: "AK_CLAUDE", Default: "claude"},
	{Name: "AK_COPILOT", Default: "copilot"},
	{Name: "AK_AGY", Default: "agy"},
	{Name: "AK_MUSE", Default: "muse"},
	{Name: "AK_GH", Default: "gh"},
	{Name: "AK_PASS_ENV"},
	{Name: "GH_CONFIG_DIR", Hashed: true},
	{Name: "AK_MAX_LIVE", Default: strconv.Itoa(DefaultMaxLive)},
	GateSettings[0], GateSettings[1], GateSettings[2], GateSettings[3],
	{Name: "AK_MAX_CHECKS", Default: strconv.Itoa(DefaultMaxChecks)},
	{Name: goenv.PVar, Default: strconv.Itoa(goenv.DefaultP)},
	{Name: contain.CapVar, Default: strconv.Itoa(contain.DefaultCap)},
	{Name: "AK_NOTIFY_CMD", Hashed: true},
	{Name: "AK_MODEL"}, {Name: "AK_COPILOT_MODEL"}, {Name: "AK_CLAUDE_MODEL"}, {Name: "AK_AGY_MODEL"},
	{Name: "AK_REASONING_EFFORT"}, {Name: "AK_COPILOT_REASONING_EFFORT"}, {Name: "AK_CLAUDE_REASONING_EFFORT"}, {Name: "AK_AGY_REASONING_EFFORT"},
	{Name: "AK_REVIEW_HARNESS"}, {Name: "AK_REVIEW_MODEL"}, {Name: "AK_REVIEW_REASONING_EFFORT"},
	{Name: "AK_REVIEW_MODELS"}, {Name: "AK_REVIEW_ROUNDS"},
	{Name: housekeep.UnmergedEnv, Default: strconv.Itoa(housekeep.Defaults.UnmergedDays)},
	{Name: housekeep.EventRetentionEnv, Default: strconv.Itoa(housekeep.Defaults.EventRetentionDays)},
}

func FingerprintPath(home string) string { return filepath.Join(home, "supervisor-fingerprint.json") }

func ReadFingerprint(home string) (Fingerprint, error) {
	var f Fingerprint
	b, err := os.ReadFile(FingerprintPath(home))
	if err == nil {
		err = json.Unmarshal(b, &f)
	}
	return f, err
}

// EnvFingerprint is what a supervisor in home running bin (a resolved
// path) would record when started with getenv's environment and no flags.
func EnvFingerprint(getenv func(string) string, home, bin string) Fingerprint {
	f := Fingerprint{Bin: bin, Build: BuildStamp(home, bin)}
	for _, s := range FingerprintSettings {
		f.Set(s.Name, getenv(s.Name), false)
	}
	return f
}

// Set records setting name's value, from a flag when flag is set. It keeps
// a hashed setting's hash and AK_PASS_ENV's sorted names, and leaves out a
// default.
func (f *Fingerprint) Set(name, val string, flag bool) {
	if flag && !slices.Contains(f.Flags, name) {
		f.Flags = append(f.Flags, name)
	}
	val = strings.TrimSpace(val)
	switch name {
	case "AK_ALLOW_UNVERIFIED":
		val = map[bool]string{true: "1"}[val == "1" || flag && val == "true"]
	case "AK_PASS_ENV":
		val = NormPassEnv(val)
	}
	for _, s := range FingerprintSettings {
		if s.Name != name {
			continue
		}
		if val != "" && s.Hashed {
			val = "sha256:" + hash([]byte(val))
		}
		if val == "" || val == s.Default {
			delete(f.Env, name)
			return
		}
	}
	if f.Env == nil {
		f.Env = map[string]string{}
	}
	f.Env[name] = val
}

func hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:6])
}

// NormPassEnv sorts AK_PASS_ENV's comma-separated names.
func NormPassEnv(s string) string {
	var ns []string
	for n := range strings.SplitSeq(s, ",") {
		if n = strings.TrimSpace(n); n != "" {
			ns = append(ns, n)
		}
	}
	slices.Sort(ns)
	return strings.Join(slices.Compact(ns), ",")
}

// BuildStamp identifies bin's build: its vcs revision, or for the plugin's
// newest build in home, a hash of the launcher's ak.stamp. "" when neither
// is known.
func BuildStamp(home, bin string) string {
	if bi, err := buildinfo.ReadFile(bin); err == nil {
		var rev string
		var dirty bool
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = s.Value
			case "vcs.modified":
				dirty = s.Value == "true"
			}
		}
		if rev != "" {
			rev = rev[:min(len(rev), 12)]
			if dirty {
				// Two dirty builds of one commit differ only in their bytes.
				rev += "+dirty"
				if b, err := os.ReadFile(bin); err == nil {
					rev += "." + hash(b)
				}
			}
			return rev
		}
	}
	if t, err := filepath.EvalSymlinks(filepath.Join(home, "bin", "ak")); err == nil && t == bin {
		if b, err := os.ReadFile(filepath.Join(home, "bin", "ak.stamp")); err == nil && len(b) > 0 {
			return "ak-mcp stamp " + hash(b)
		}
	}
	return ""
}

// recordFingerprint writes cfg's fingerprint for this process, or removes
// an older one when it has none to give. Open calls it as soon as it leads,
// before cfg.Opened tells a restart it is up, so check_setup never reads a
// restarted supervisor as one with no fingerprint.
func recordFingerprint(cfg Config) {
	p := FingerprintPath(cfg.Home)
	if cfg.Fingerprint == nil {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			cfg.Log.Printf("fingerprint: %v", err)
		}
		return
	}
	f := *cfg.Fingerprint
	f.PID, f.PIDStart = os.Getpid(), proc.StartTime(os.Getpid())
	b, err := json.Marshal(f)
	tmp := p + ".tmp"
	if err == nil {
		err = os.WriteFile(tmp, b, 0o600)
	}
	if err == nil {
		err = os.Rename(tmp, p)
	}
	if err != nil {
		// check_setup then says it can't tell whether this one is out of date.
		cfg.Log.Printf("fingerprint: %v", err)
		os.Remove(tmp)
	}
}

// dropFingerprint removes the fingerprint an open that then failed recorded.
func dropFingerprint(cfg Config) {
	if err := os.Remove(FingerprintPath(cfg.Home)); err != nil && !os.IsNotExist(err) {
		cfg.Log.Printf("fingerprint: %v", err)
	}
}
