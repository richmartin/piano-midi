package music

import (
	"math"
	"sort"
)

// A recording's velocities, put on MIDI's own scale.
//
// The library's recordings come from everywhere (converted piano rolls, modern captures, old
// sequencer files), so their velocities mean nothing in particular: one file's loudest note is 60,
// another never drops below 90. A score Zeus performed is different: its velocities are meant, and
// are never touched. So before a recording goes to any instrument its own spread is laid onto the
// part of the scale ordinary piano music lives in: its soft end (5th percentile) near piano, its
// loud end (95th) near forte, the middle between. A narrow file is opened out, but never by more
// than three times (a piece that really is all one dynamic stays close to that); a wide one is
// drawn in. What a velocity then means on a particular instrument is that instrument's business.
const (
	normSoft    = 30.0  // where a recording's soft end goes: about piano
	normLoud    = 102.0 // and its loud end: about forte
	normStretch = 3.0
)

// Normalise returns the events with their note-on velocities on MIDI's scale. The input is not
// changed. Events with no notes come back as they are.
func Normalise(ev []Event) []Event {
	var vs []int
	for _, e := range ev {
		if e.Kind == On {
			vs = append(vs, e.B)
		}
	}
	if len(vs) == 0 {
		return ev
	}
	sort.Ints(vs)
	lo, hi := float64(vs[len(vs)*5/100]), float64(vs[min(len(vs)-1, len(vs)*95/100)])
	stretch := 0.0 // a file all at one velocity plays at the middle
	if hi > lo {
		stretch = math.Min(normStretch, (normLoud-normSoft)/(hi-lo))
	}
	mid, centre := (lo+hi)/2, (normSoft+normLoud)/2
	out := make([]Event, len(ev))
	copy(out, ev)
	for i, e := range out {
		if e.Kind == On {
			out[i].B = clamp(int(math.Round(centre+(float64(e.B)-mid)*stretch)), 1, 127)
		}
	}
	return out
}
