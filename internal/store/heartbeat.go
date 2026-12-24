package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// HeartbeatMeta is "<epoch>:<unix seconds>:<event id>:<ticked>:<interval>"
// for the leader of that epoch. With ticked 1 it is when that leader last
// finished a tick and the last event it handled (acked, rejections included;
// 0 for none since it started). With ticked 0 it is when the leader opened,
// before any tick finished. interval is its tick interval in seconds, 0 when
// not known yet. A supervisor built before heartbeats never writes it, and a
// leader from such a build leaves a newer one's record behind under the old
// epoch; see LeaderHeartbeat.
const HeartbeatMeta = "heartbeat"

// Heartbeat is the current leader's last recorded tick.
type Heartbeat struct {
	At       int64 // unix seconds
	Event    int64 // the last event handled, 0 for none
	Ticked   bool  // false until a tick has finished: At is when the leader opened
	Interval int64 // the tick interval in seconds, 0 when not known
}

// SetHeartbeat records a finished tick, or with h.Ticked false the start, of
// the leader of epoch.
func SetHeartbeat(q Q, epoch int64, h Heartbeat) error {
	ticked := 0
	if h.Ticked {
		ticked = 1
	}
	return SetMeta(q, HeartbeatMeta, fmt.Sprintf("%d:%d:%d:%d:%d", epoch, h.At, h.Event, ticked, h.Interval))
}

// LeaderHeartbeat reads the current leader's heartbeat and the pid the
// leader row records. known is false when there is no leader or it recorded
// none, as one from an older build doesn't.
func LeaderHeartbeat(q Q) (h Heartbeat, pid int, known bool, err error) {
	// Only the epoch and pid, which every schema since the leader table has,
	// so a peek at an older supervisor's database reads too.
	var epoch int64
	err = q.QueryRow(`SELECT epoch, pid FROM leader WHERE id = 1`).Scan(&epoch, &pid)
	if errors.Is(err, sql.ErrNoRows) {
		return Heartbeat{}, 0, false, nil
	}
	if err != nil {
		return Heartbeat{}, 0, false, err
	}
	v, ok, err := MetaValue(q, HeartbeatMeta)
	if err != nil || !ok {
		return Heartbeat{}, pid, false, err
	}
	parts := strings.Split(v, ":")
	if len(parts) != 5 || parts[0] != strconv.FormatInt(epoch, 10) {
		return Heartbeat{}, pid, false, nil
	}
	at, err1 := strconv.ParseInt(parts[1], 10, 64)
	ev, err2 := strconv.ParseInt(parts[2], 10, 64)
	iv, err3 := strconv.ParseInt(parts[4], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || parts[3] != "0" && parts[3] != "1" {
		return Heartbeat{}, pid, false, nil
	}
	return Heartbeat{At: at, Event: ev, Ticked: parts[3] == "1", Interval: iv}, pid, true, nil
}
