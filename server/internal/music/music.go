// Package music is what every part of the server agrees a piece of piano music is once it is ready
// to be played: a flat list of timed events (notes and the pedals), whether it came from a MIDI
// recording (package smf) or from Zeus's performance of a score (Perform, below).
//
// A device (the grand through pianod, a browser's own synthesiser, a MIDI instrument plugged into
// a phone) is sent these and nothing else; anything particular to one instrument is the device's
// business, not the server's.
package music

import (
	"encoding/json"
	"math"
	"sort"
)

// Event kinds.
const (
	On  = "on"  // A = note, B = velocity (1–127)
	Off = "off" // A = note
	CC  = "cc"  // A = controller (64 sustain, 66 sostenuto, 67 soft), B = value
)

// Event is one thing the instrument does, Time seconds from the start of the piece. Staff is the
// staff a note is printed on (1 upper = right hand, 2 lower = left) when the piece knows; 0 otherwise.
type Event struct {
	Kind  string
	Time  float64
	A, B  int
	Staff int
	// Figure is not 0 on the notes of one ornament played out (a trill, a mordent, grace notes
	// with their main note): the pieces of one figure share a number. An instrument may then
	// treat the figure as one thing, e.g. space its strikes as its own action allows.
	Figure int
}

// MarshalJSON writes an event compactly, as the devices read it: [time, kind, a, b] and the staff
// when there is one.
func (e Event) MarshalJSON() ([]byte, error) {
	t := math.Round(e.Time*10000) / 10000
	if e.Figure != 0 {
		return json.Marshal([]any{t, e.Kind, e.A, e.B, e.Staff, e.Figure})
	}
	if e.Staff != 0 {
		return json.Marshal([]any{t, e.Kind, e.A, e.B, e.Staff})
	}
	return json.Marshal([]any{t, e.Kind, e.A, e.B})
}

// Note is one performed note of Zeus's /ai/v1/perform result.
type Note struct {
	StartMs      float64  `json:"startMs"`
	EndMs        float64  `json:"endMs"`
	Pitch        int      `json:"pitch"`
	Velocity     int      `json:"velocity"`
	Part         string   `json:"part,omitempty"`
	Measure      any      `json:"measure,omitempty"`
	NoteID       string   `json:"noteId,omitempty"`
	Staff        *int     `json:"staff,omitempty"`
	ScoreNoteID  string   `json:"scoreNoteId,omitempty"`
	ScoreTiedIDs []string `json:"scoreTiedIds,omitempty"`
	// Ornament is set on a note that is one piece of a figure Zeus played out: the sign's name
	// ("trill-mark", "inverted-mordent", "turn", …) or "grace". Every piece carries the printed
	// note's ScoreNoteID, so several performed notes may name one printed note.
	Ornament string `json:"ornament,omitempty"`
}

// Pedal is one pedal move of a performance.
type Pedal struct {
	AtMs  float64 `json:"atMs"`
	CC    int     `json:"cc"`
	Value int     `json:"value"`
}

// MeasureRef says which printed measure a performed bar is (a repeat plays one twice).
type MeasureRef struct {
	Index   int `json:"index"`
	Measure any `json:"measure"`
}

// Perform is Zeus's performance of a score, as much of it as the server uses. Fields the server
// does not read are kept in Extra so the stored file loses nothing.
type Perform struct {
	Notes           []Note            `json:"notes"`
	Pedals          []Pedal           `json:"pedals"`
	BarsMs          []float64         `json:"barsMs"`
	MeasureMap      []MeasureRef      `json:"measureMap"`
	TempoBpm        *float64          `json:"tempoBpm,omitempty"`
	WrittenTempoBpm *float64          `json:"writtenTempoBpm,omitempty"`
	DurationMs      float64           `json:"durationMs"`
	Style           string            `json:"style,omitempty"`
	Warnings        []any             `json:"warnings,omitempty"`
	Model           string            `json:"model,omitempty"`
	Revision        string            `json:"revision,omitempty"`
	Artefacts       map[string]string `json:"artefacts,omitempty"`
}

// HandsOf is the staves a performance's notes are printed on, when every note says and there is
// more than one: then each hand can be played or left out. Nil when there is nothing to choose.
func HandsOf(p *Perform) []int {
	if p == nil || len(p.Notes) == 0 {
		return nil
	}
	seen := map[int]bool{}
	for _, n := range p.Notes {
		if n.Staff == nil {
			return nil
		}
		seen[*n.Staff] = true
	}
	if len(seen) < 2 {
		return nil
	}
	out := make([]int, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	sort.Ints(out)
	return out
}

func clamp(v, lo, hi int) int { return max(lo, min(hi, v)) }

var order = map[string]int{Off: 0, CC: 1, On: 2} // at one instant: release, pedal, then strike

// Sort puts events in playing order.
func Sort(ev []Event) {
	sort.SliceStable(ev, func(i, j int) bool {
		if ev[i].Time != ev[j].Time {
			return ev[i].Time < ev[j].Time
		}
		return order[ev[i].Kind] < order[ev[j].Kind]
	})
}

// Events is a performance as timed events, every note carrying its staff (a device leaves a hand
// out by skipping that staff's notes; the pedals always come, since a lone hand is still pedalled
// as written). Notes outside MIDI's range or with no length are dropped.
func Events(p *Perform) []Event {
	if p == nil {
		return nil
	}
	out := make([]Event, 0, 2*len(p.Notes)+len(p.Pedals))
	figures := map[string]int{} // the printed note a figure decorates -> the figure's number
	for _, n := range p.Notes {
		if n.Pitch < 0 || n.Pitch > 127 || n.EndMs <= n.StartMs {
			continue
		}
		staff := 0
		if n.Staff != nil {
			staff = *n.Staff
		}
		figure := 0
		if n.Ornament != "" && n.ScoreNoteID != "" {
			if figures[n.ScoreNoteID] == 0 {
				figures[n.ScoreNoteID] = len(figures) + 1
			}
			figure = figures[n.ScoreNoteID]
		}
		out = append(out, Event{On, n.StartMs / 1000, n.Pitch, clamp(n.Velocity, 1, 127), staff, figure},
			Event{Off, n.EndMs / 1000, n.Pitch, 0, staff, figure})
	}
	for _, pd := range p.Pedals {
		out = append(out, Event{Kind: CC, Time: pd.AtMs / 1000, A: pd.CC, B: clamp(pd.Value, 0, 127)})
	}
	Sort(out)
	return out
}

// Duration is when the last event happens, in seconds.
func Duration(ev []Event) float64 {
	d := 0.0
	for _, e := range ev {
		d = math.Max(d, e.Time)
	}
	return d
}

// Sheet is what the score page needs to follow the playing, compactly: the bar clock, and every
// note as [startMs, endMs, pitch, staff (0: unknown), performed bar index, printed note id ("" if
// none), and the ids tied on when there are any].
type Sheet struct {
	BarsMs       []int    `json:"barsMs"`
	Measures     []any    `json:"measures"`
	Notes        [][]any  `json:"notes"`
	Hands        []int    `json:"hands"`
	Tempo        *float64 `json:"tempo"`
	WrittenTempo *float64 `json:"writtenTempo"`
	Style        string   `json:"style"`
	DurationMs   float64  `json:"durationMs"`
}

// SheetOf makes the page's view of a performance.
func SheetOf(p *Perform) Sheet {
	notes := append([]Note(nil), p.Notes...)
	sort.SliceStable(notes, func(i, j int) bool { return notes[i].StartMs < notes[j].StartMs })
	s := Sheet{BarsMs: []int{}, Measures: []any{}, Notes: [][]any{}, Hands: HandsOf(p), Tempo: p.TempoBpm,
		WrittenTempo: p.WrittenTempoBpm, Style: p.Style, DurationMs: p.DurationMs}
	if s.Hands == nil {
		s.Hands = []int{}
	}
	for _, b := range p.BarsMs {
		s.BarsMs = append(s.BarsMs, int(math.Round(b)))
	}
	mm := append([]MeasureRef(nil), p.MeasureMap...)
	sort.SliceStable(mm, func(i, j int) bool { return mm[i].Index < mm[j].Index })
	for _, m := range mm {
		s.Measures = append(s.Measures, m.Measure)
	}
	i := 0
	for _, n := range notes {
		for i+2 < len(p.BarsMs) && p.BarsMs[i+1] <= n.StartMs {
			i++
		}
		staff := 0
		if n.Staff != nil {
			staff = *n.Staff
		}
		row := []any{int(math.Round(n.StartMs)), int(math.Round(n.EndMs)), n.Pitch, staff, i, n.ScoreNoteID}
		if len(n.ScoreTiedIDs) > 0 {
			row = append(row, n.ScoreTiedIDs)
		}
		s.Notes = append(s.Notes, row)
	}
	return s
}
