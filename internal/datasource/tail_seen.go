package datasource

import (
	"math"
	"slices"
)

// tailMaxSeen bounds the memory of TailSeen, about 1 MiB per session.
const tailMaxSeen = 25_000

// TailKey identifies a row of a tail: its timestamp in Unix nanoseconds and a
// hash of its content.
type TailKey struct {
	TS  int64
	Sum uint64
}

// TailSeen remembers the rows that a polling tail sent, so that reading the
// lookback window again sends none twice. When the window holds more than
// tailMaxSeen rows, it forgets the oldest and From shortens the window, so the
// tail can miss late rows but does not repeat any.
type TailSeen struct {
	keys map[TailKey]struct{}
	// floor is where the known rows start.
	floor int64
	// newest is the newest timestamp added.
	newest int64
}

func NewTailSeen() *TailSeen {
	return &TailSeen{keys: map[TailKey]struct{}{}, floor: math.MinInt64, newest: math.MinInt64}
}

// Add remembers a row and reports whether to send it. Add the rows of a scan
// oldest first.
func (s *TailSeen) Add(key TailKey) bool {
	// A scan reads forward, so a row at the newest timestamp is new even when
	// the floor has passed it. An older one may have been sent.
	if key.TS < s.floor && key.TS < s.newest {
		return false
	}
	s.newest = max(s.newest, key.TS)
	if _, ok := s.keys[key]; ok {
		return false
	}
	if len(s.keys) >= tailMaxSeen {
		s.forgetOldest()
	}
	s.keys[key] = struct{}{}
	return true
}

// From returns where a scan of the window that starts at windowStart may
// begin.
func (s *TailSeen) From(windowStart int64) int64 {
	return max(windowStart, s.floor)
}

// Forget drops the rows before windowStart, which no later scan reads.
func (s *TailSeen) Forget(windowStart int64) {
	for key := range s.keys {
		if key.TS < windowStart {
			delete(s.keys, key)
		}
	}
}

// forgetOldest drops the oldest quarter of the rows, and every other row that
// shares the last dropped timestamp, and raises the floor past them. The rest
// moves to a new map, because a map that is deleted from can keep growing.
func (s *TailSeen) forgetOldest() {
	stamps := make([]int64, 0, len(s.keys))
	for key := range s.keys {
		stamps = append(stamps, key.TS)
	}
	slices.Sort(stamps)
	s.floor = stamps[len(stamps)/4] + 1
	kept := make(map[TailKey]struct{}, len(stamps))
	for key := range s.keys {
		if key.TS >= s.floor {
			kept[key] = struct{}{}
		}
	}
	s.keys = kept
}
