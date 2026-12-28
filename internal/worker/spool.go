package worker

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// SpoolName is the file in a run dir where ak hook keeps a hook it couldn't
// relay because no supervisor answered. The next supervisor replays it with
// DrainSpool.
const SpoolName = "hook-spool.jsonl"

const (
	// maxSpool caps the spool. Spooled hooks fire about once per turn, so
	// a restart never gets near it.
	maxSpool = 64 << 10
	// maxSpoolDetail keeps each line far under maxSpoolLine.
	maxSpoolDetail = 1 << 10
)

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
	if err != nil {
		return err
	}
	line = append(line, '\n')
	f, err := os.OpenFile(filepath.Join(runDir, SpoolName), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if fi.Size()+int64(len(line)) > maxSpool {
		err := fmt.Errorf("hook spool is full (%d bytes), so this hook is lost", fi.Size())
		logHookError(runDir, e.Event, err)
		return err
	}
	// One write, so concurrent hooks don't interleave their lines.
	_, err = f.Write(line)
	return err
}
