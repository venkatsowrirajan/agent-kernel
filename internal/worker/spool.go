package worker

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// SpoolName is the file in a run dir where ak hook keeps a hook it couldn't
// relay because no supervisor answered. The next supervisor replays it with
// DrainSpool.
const SpoolName = "hook-spool.jsonl"

const (
	// maxSpool caps the spool. Spooled hooks fire about once per turn, so
	// a restart never gets near it.
	maxSpool = 64 << 10
	// maxSpoolLine is the longest line DrainSpool reads.
	maxSpoolLine = 4 << 10
	// maxSpoolDetail keeps each line far under maxSpoolLine.
	maxSpoolDetail = 1 << 10
)

// drainingName holds a spool while DrainSpool reads it. A hook that opens
// the spool after the rename appends to a fresh one, Spool writes again a
// line that lands here after the rename, and a drain that crashed leaves
// this for the next one.
const drainingName = "hook-spool.draining"

// spoolKinds are the hooks ak hook spools. An activity hook only bumps the
// run's last activity, so it isn't kept.
var spoolKinds = []string{adapter.HookBusy, adapter.HookIdle, adapter.HookExiting, adapter.HookFatal}

// SpoolEntry is one hook in the spool. The worker can write the file, so
// DrainSpool treats each entry as untrusted.
type SpoolEntry struct {
	Token  string `json:"token"`
	Kind   string `json:"kind"`
	Event  string `json:"event"`
	Detail string `json:"detail,omitempty"`
	At     int64  `json:"at"` // unix seconds when the harness fired the hook
}

// Spool appends e to runDir's spool. It returns ErrStale and writes nothing
// once the run has ended, and refuses a full spool with a line in
// hook-errors.log.
func Spool(runDir string, e SpoolEntry) error {
	if _, err := os.Lstat(filepath.Join(runDir, EndedName)); err == nil {
		return ErrStale
	}
	if len(e.Detail) > maxSpoolDetail {
		e.Detail = e.Detail[:maxSpoolDetail]
	}
	line, err := json.Marshal(e)
	// JSON escapes some bytes as six, so cut the detail until the line fits
	// what DrainSpool reads.
	for err == nil && len(line) > maxSpoolLine && e.Detail != "" {
		e.Detail = e.Detail[:len(e.Detail)/2]
		line, err = json.Marshal(e)
	}
	if err != nil {
		return err
	}
	line = append(line, '\n')
	// A drain can rename the spool after this opens it, and then the line
	// lands in a file the drain may have read already. Write it again to the
	// fresh spool. If the drain read it too, its replay keys on the line, so
	// it is still inserted once.
	for range 3 {
		if moved, err := spoolLine(runDir, e.Event, line); err != nil || !moved {
			return err
		}
	}
	return nil
}

// afterSpoolOpen lets a test drain the spool between spoolLine's open and
// its write.
var afterSpoolOpen func()

// spoolLine appends line to runDir's spool and says whether the spool was
// moved away while it wrote.
func spoolLine(runDir, event string, line []byte) (moved bool, err error) {
	path := filepath.Join(runDir, SpoolName)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return false, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return false, err
	}
	if fi.Size()+int64(len(line)) > maxSpool {
		err := fmt.Errorf("hook spool is full (%d bytes), so this hook is lost", fi.Size())
		logHookError(runDir, event, err)
		return false, err
	}
	if afterSpoolOpen != nil {
		afterSpoolOpen()
	}
	// One write, so concurrent hooks don't interleave their lines.
	if _, err := f.Write(line); err != nil {
		return false, err
	}
	now, err := os.Lstat(path)
	return err != nil || !os.SameFile(fi, now), nil
}

// DrainSpool replays runDir's spool for run r into s and removes it. It
// replays one entry: the first fatal one, or else the one that fired last.
// The event is stamped with the hook's fire time, clamped to the run's life,
// and isn't replayed when a hook at least as new is already stored for the
// run. Lines that don't belong to r are noted in hook-errors.log and skipped.
// A draining file an earlier drain left is read first, and its replay is
// keyed so it is never inserted twice.
func DrainSpool(s *store.Store, now int64, runDir string, r *store.Run) (replayed int, err error) {
	draining := filepath.Join(runDir, drainingName)
	if _, err := os.Lstat(draining); errors.Is(err, os.ErrNotExist) {
		if err := os.Rename(filepath.Join(runDir, SpoolName), draining); errors.Is(err, os.ErrNotExist) {
			return 0, nil
		} else if err != nil {
			return 0, err
		}
	} else if err != nil {
		return 0, err
	}
	f, err := openRegular(draining)
	if err != nil && !transient(err) {
		// The worker put something there that can't be read as a spool,
		// such as a FIFO, which would block, or a socket, a directory or an
		// unreadable file, which would fail every drain. Drop it.
		logHookError(runDir, "spool", fmt.Errorf("%w, so it is removed", err))
		return 0, discard(runDir, draining)
	} else if err != nil {
		return 0, err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSpool+1))
	f.Close()
	if err != nil {
		return 0, err
	}
	if len(data) > maxSpool {
		logHookError(runDir, "spool", fmt.Errorf("over %d bytes; lines past that are dropped", maxSpool))
		data = data[:bytes.LastIndexByte(data[:maxSpool], '\n')+1]
	}
	var pick *SpoolEntry
	var pickLine []byte
	for i, line := range bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		e, err := parseSpoolLine(line, r.Token)
		if err != nil {
			logHookError(runDir, fmt.Sprintf("spool line %d", i+1), err)
			continue
		}
		if pick == nil || pick.Kind != adapter.HookFatal && (e.Kind == adapter.HookFatal || e.At >= pick.At) {
			pick, pickLine = &e, line
		}
	}
	if pick != nil {
		if replayed, err = replaySpooled(s, now, r, *pick, pickLine); err != nil {
			return 0, err
		}
	}
	return replayed, os.Remove(draining)
}

// junkPrefix names what discard moves aside in a run dir.
const junkPrefix = "hook-spool.junk."

// discard removes path from runDir. When the worker made it something
// RemoveAll can't empty, such as a dir holding a read-only dir, it moves it
// aside under a fresh name, so the next drain can rename a new spool in.
// It first clears what earlier calls moved aside, where it can.
func discard(runDir, path string) error {
	if err := os.RemoveAll(path); err == nil {
		return nil
	}
	if old, err := filepath.Glob(filepath.Join(runDir, junkPrefix+"*")); err == nil {
		for _, p := range old {
			os.RemoveAll(p)
		}
	}
	// A rename within one dir doesn't need write access to a dir it moves.
	return os.Rename(path, filepath.Join(runDir, junkPrefix+nonce()))
}

var errNotRegular = fmt.Errorf("%s isn't a regular file", drainingName)

// openRegular opens path for reading without following a symlink or
// blocking on a FIFO, and returns errNotRegular unless it is a regular file.
func openRegular(path string) (*os.File, error) {
	if fi, err := os.Lstat(path); err != nil {
		return nil, err
	} else if !fi.Mode().IsRegular() {
		return nil, errNotRegular
	}
	// It can be swapped after the Lstat, so the open guards too.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENXIO) {
		return nil, errNotRegular
	} else if err != nil {
		return nil, err
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		if err == nil {
			err = errNotRegular
		}
		return nil, err
	}
	return f, nil
}

// transient says whether err opening a spool may pass on its own, so the
// spool is kept for the next drain.
func transient(err error) bool {
	for _, e := range []syscall.Errno{syscall.EINTR, syscall.EMFILE, syscall.ENFILE, syscall.ENOMEM} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// parseSpoolLine reads one spool line written for the run with token.
func parseSpoolLine(line []byte, token string) (SpoolEntry, error) {
	var e SpoolEntry
	if len(line) > maxSpoolLine {
		return e, fmt.Errorf("over %d bytes", maxSpoolLine)
	}
	if err := json.Unmarshal(line, &e); err != nil {
		return e, err
	}
	if subtle.ConstantTimeCompare([]byte(e.Token), []byte(token)) != 1 {
		return e, errors.New("token isn't the run's")
	}
	if !slices.Contains(spoolKinds, e.Kind) {
		return e, fmt.Errorf("kind %q isn't spooled", e.Kind)
	}
	return e, nil
}

// replaySpooled inserts e as the hook event the relay would have made, unless
// a hook stored for r is at least as new.
func replaySpooled(s *store.Store, now int64, r *store.Run, e SpoolEntry, line []byte) (int, error) {
	at := max(r.StartedAt, min(e.At, now))
	var newest *int64
	if err := s.DB.QueryRow(`SELECT MAX(created_at) FROM events WHERE run_id = ? AND source = 'hook'`, r.ID).Scan(&newest); err != nil {
		return 0, err
	}
	if newest != nil && at <= *newest {
		return 0, nil
	}
	sum := sha256.Sum256(line)
	_, inserted, err := store.InsertEvent(s.DB, at, store.NewEvent{Source: "hook", Type: "hook." + e.Kind, LaneID: r.LaneID,
		RunID: r.ID, Token: r.Token, DedupKey: fmt.Sprintf("hookspool:%d:%s", r.ID, hex.EncodeToString(sum[:8])),
		Payload: map[string]string{"event": e.Event, "detail": e.Detail}})
	if err != nil || !inserted {
		return 0, err
	}
	return 1, nil
}
