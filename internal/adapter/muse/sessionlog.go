package muse

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
)

// muse writes one session log per session, at
// $XDG_DATA_HOME/muse/sessions/YYYY/MM/DD/<session uuid>/session.jsonl. Its
// first record names the workspace, and each turn is one run: a
// {"kind":"run","event":{"kind":"started"}} payload, then a matching
// "terminal" one, completed or cancelled. Sub-agents log under
// <session uuid>/subagent/, which the depth of the globs below leaves out.

// bindingFile is the run-dir file that ties a run to its session log.
const bindingFile = "muse-session.json"

// binding is what a run knows of its muse session.
type binding struct {
	// Session is the kernel's session id (LaunchSpec.HarnessSessionID),
	// which a resume of this run names.
	Session string `json:"session"`
	// Config and Data are the run's XDG_CONFIG_HOME and XDG_DATA_HOME.
	Config string `json:"config"`
	Data   string `json:"data"`
	// Roots are the worktree as given and resolved, either of which muse
	// may log as the workspace root.
	Roots []string `json:"roots"`
	// Since is when the run was prepared: its log is written after.
	Since int64 `json:"since"`
	// Resume is the muse session uuid this run resumes, or "".
	Resume string `json:"resume,omitempty"`
	// Log is the session log, once LogState has found exactly one, or the
	// resumed session's from the start.
	Log string `json:"log,omitempty"`
	// From is where this run's part of Log starts. A resumed log holds the
	// earlier runs' turns, and one cut off by a kill never closes.
	From int64 `json:"from,omitempty"`
}

func newBinding(s adapter.LaunchSpec, env []string) (binding, error) {
	config, data, err := xdgDirs(env)
	if err != nil {
		return binding{}, err
	}
	wt, err := filepath.Abs(s.Worktree)
	if err != nil {
		return binding{}, err
	}
	b := binding{Session: s.HarnessSessionID, Config: config, Data: data, Roots: []string{wt}, Since: time.Now().Unix()}
	if real, err := filepath.EvalSymlinks(wt); err == nil && real != wt {
		b.Roots = append(b.Roots, real)
	}
	if s.Resume {
		if log := resumeLog(s.RunDir, s.HarnessSessionID); log != "" {
			if fi, err := os.Stat(log); err == nil {
				b.Resume, b.Log, b.From = filepath.Base(filepath.Dir(log)), log, fi.Size()
			}
		}
	}
	return b, nil
}

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// resumeLog is the session log that the latest earlier run of the lane
// with kernel session id bound, or "". Run dirs sit side by side under the
// lane's dir.
func resumeLog(runDir, session string) string {
	dirs, _ := filepath.Glob(filepath.Join(filepath.Dir(runDir), "*", bindingFile))
	best, log := int64(-1), ""
	for _, p := range dirs {
		if filepath.Dir(p) == runDir {
			continue
		}
		b, err := readBinding(filepath.Dir(p))
		if err == nil && session != "" && b.Session == session && b.Log != "" &&
			uuidRE.MatchString(filepath.Base(filepath.Dir(b.Log))) && b.Since > best {
			best, log = b.Since, b.Log
		}
	}
	return log
}

func readBinding(runDir string) (binding, error) {
	var b binding
	data, err := os.ReadFile(filepath.Join(runDir, bindingFile))
	if err == nil {
		err = json.Unmarshal(data, &b)
	}
	return b, err
}

func writeBinding(runDir string, b binding) error {
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	tmp := filepath.Join(runDir, bindingFile+".tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(runDir, bindingFile))
}

func sessionsDir(data string) string { return filepath.Join(data, "muse", "sessions") }

// findLog is the one session log of the fresh run prepared in runDir, or ""
// while there is none or more than one could be it: a main log written since
// the run was prepared whose workspace is the run's worktree. Mtimes are
// compared in whole seconds, so a log an earlier run of the lane bound is
// skipped by name: it may have been written in the second this run was
// prepared.
func findLog(b binding, runDir string) string {
	bound := map[string]bool{}
	siblings, _ := filepath.Glob(filepath.Join(filepath.Dir(runDir), "*", bindingFile))
	for _, p := range siblings {
		if sb, err := readBinding(filepath.Dir(p)); err == nil && filepath.Dir(p) != runDir && sb.Log != "" {
			bound[sb.Log] = true
		}
	}
	logs, _ := filepath.Glob(filepath.Join(sessionsDir(b.Data), "*", "*", "*", "*", "session.jsonl"))
	var found []string
	for _, p := range logs {
		if fi, err := os.Stat(p); err != nil || fi.ModTime().Unix() < b.Since || bound[p] {
			continue
		}
		if slices.Contains(b.Roots, workspaceRoot(p)) {
			found = append(found, p)
		}
	}
	if len(found) != 1 {
		return ""
	}
	return found[0]
}

// workspaceRoot reads the workspace_root of a log's first record.
func workspaceRoot(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	line, _ := bufio.NewReaderSize(io.LimitReader(f, 1<<20), 64<<10).ReadBytes('\n')
	var rec struct {
		Payload struct {
			Record struct {
				WorkspaceRoot string `json:"workspace_root"`
			} `json:"record"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return ""
	}
	return rec.Payload.Record.WorkspaceRoot
}

// logCache keeps each log's fold, by path and start offset, so a poll reads
// only what was appended.
type logCache struct {
	mu    sync.Mutex
	folds map[string]*fold
}

// fold is the run state of a log up to off, the end of its last whole line.
type fold struct {
	off  int64
	runs int
	open map[string]bool
}

// LogState reads the session log of the run prepared in runDir: HookBusy
// while a run is open, HookIdle once every run has ended, and "" when the
// log isn't found yet or has no run. mark changes whenever the log gains a
// record.
func (a *Adapter) LogState(_ adapter.Handle, runDir string) (state, mark string) {
	b, err := readBinding(runDir)
	if err != nil {
		return "", ""
	}
	if b.Log == "" {
		if b.Log = findLog(b, runDir); b.Log == "" {
			return "", ""
		}
		// Pin it, so later polls and a resume name this session.
		if writeBinding(runDir, b) != nil {
			return "", ""
		}
	}
	open, runs, off, ok := a.logs.read(b.Log, b.From)
	if !ok {
		return "", ""
	}
	mark = strconv.FormatInt(off, 10)
	switch {
	case open > 0:
		return adapter.HookBusy, mark
	case runs > 0:
		return adapter.HookIdle, mark
	}
	return "", mark
}

// read folds what was appended to path, from offset from on, since the last
// read, and returns how many runs are open, how many started, and how far it
// has read. ok is false when the log can't be read.
func (c *logCache) read(path string, from int64) (open, runs int, off int64, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.folds == nil {
		c.folds = map[string]*fold{}
	}
	file, err := os.Open(path)
	if err != nil {
		return 0, 0, 0, false
	}
	defer file.Close()
	key := path + "@" + strconv.FormatInt(from, 10)
	f := c.folds[key]
	if fi, err := file.Stat(); err != nil {
		return 0, 0, 0, false
	} else if f == nil || fi.Size() < f.off {
		// New, or rewritten shorter: start over.
		f = &fold{off: from, open: map[string]bool{}}
		c.folds[key] = f
	}
	if _, err := file.Seek(f.off, io.SeekStart); err != nil {
		return 0, 0, 0, false
	}
	r := bufio.NewReader(file)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			break // a partial last line waits for the next read
		}
		f.off += int64(len(line))
		f.apply(line)
	}
	return len(f.open), f.runs, f.off, true
}

// apply folds one record. Only a payload of kind run counts: tool batches
// reuse the started event shape, and cleanup effects carry a nested
// {"record":{"kind":"terminal"}}.
func (f *fold) apply(line []byte) {
	var rec struct {
		Payload struct {
			Kind  string `json:"kind"`
			RunID string `json:"run_id"`
			Event struct {
				Kind string `json:"kind"`
			} `json:"event"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Payload.Kind != "run" || rec.Payload.RunID == "" {
		return
	}
	switch rec.Payload.Event.Kind {
	case "started":
		f.runs++
		f.open[rec.Payload.RunID] = true
	case "terminal":
		delete(f.open, rec.Payload.RunID)
	}
}
