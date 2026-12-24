package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// HeartbeatMeta is "<epoch>:<unix seconds>:<event id>": when the leader of
// that epoch last finished a tick, and the last event it applied (0 for none
// since it started). A supervisor built before heartbeats never writes it,
// and a leader from such a build leaves a newer one's record behind under
// the old epoch; see LeaderHeartbeat.
const HeartbeatMeta = "heartbeat"

// Heartbeat is the current leader's last recorded tick.
type Heartbeat struct {
	At    int64 // unix seconds
	Event int64 // the last event applied, 0 for none
}

// SetHeartbeat records a finished tick of the leader of epoch.
func SetHeartbeat(q Q, epoch int64, h Heartbeat) error {
	return SetMeta(q, HeartbeatMeta, fmt.Sprintf("%d:%d:%d", epoch, h.At, h.Event))
}

// LeaderHeartbeat reads the current leader's heartbeat. known is false when
// there is no leader or it recorded none, as one from an older build doesn't.
func LeaderHeartbeat(q Q) (h Heartbeat, known bool, err error) {
	// Only the epoch, which every schema since the leader table has, so a
	// peek at an older supervisor's database reads too.
	var epoch int64
	err = q.QueryRow(`SELECT epoch FROM leader WHERE id = 1`).Scan(&epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return Heartbeat{}, false, nil
	}
	if err != nil {
		return Heartbeat{}, false, err
	}
	v, ok, err := MetaValue(q, HeartbeatMeta)
	if err != nil || !ok {
		return Heartbeat{}, false, err
	}
	parts := strings.Split(v, ":")
	if len(parts) != 3 || parts[0] != strconv.FormatInt(epoch, 10) {
		return Heartbeat{}, false, nil
	}
	at, err1 := strconv.ParseInt(parts[1], 10, 64)
	ev, err2 := strconv.ParseInt(parts[2], 10, 64)
	if err1 != nil || err2 != nil {
		return Heartbeat{}, false, nil
	}
	return Heartbeat{At: at, Event: ev}, true, nil
}
