package music

import (
	"encoding/json"
	"reflect"
	"testing"
)

func ip(i int) *int { return &i }

var perform = &Perform{
	Notes: []Note{
		{StartMs: 1000, EndMs: 1900, Pitch: 48, Velocity: 50, Staff: ip(2), ScoreNoteID: "zn2", ScoreTiedIDs: []string{"zn3"}},
		{StartMs: 0, EndMs: 500, Pitch: 72, Velocity: 300, Staff: ip(1), ScoreNoteID: "zn1"},
		{StartMs: 5, EndMs: 5, Pitch: 60, Velocity: 60, Staff: ip(1)},  // no length: dropped
		{StartMs: 5, EndMs: 9, Pitch: 200, Velocity: 60, Staff: ip(1)}, // off the keyboard: dropped
	},
	Pedals: []Pedal{{AtMs: 0, CC: 64, Value: 127}, {AtMs: 500, CC: 64, Value: 0}},
	BarsMs: []float64{0, 1000, 2000}, MeasureMap: []MeasureRef{{1, 2}, {0, 1}}, DurationMs: 2000, Style: "musical",
}

func TestEventsAreInPlayingOrderAndCarryTheirStaff(t *testing.T) {
	got := Events(perform)
	want := []Event{
		{CC, 0, 64, 127, 0, 0}, {On, 0, 72, 127, 1, 0}, // pedal before the strike; velocity kept in range
		{Off, 0.5, 72, 0, 1, 0}, {CC, 0.5, 64, 0, 0, 0}, // release before the pedal
		{On, 1, 48, 50, 2, 0}, {Off, 1.9, 48, 0, 2, 0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	if Duration(got) != 1.9 {
		t.Fatalf("duration %v", Duration(got))
	}
	b, _ := json.Marshal(got[:2])
	if string(b) != `[[0,"cc",64,127],[0,"on",72,127,1]]` {
		t.Fatalf("wire form %s", b)
	}
}

func TestHandsOnlyWhenEveryNoteSaysAndThereAreTwo(t *testing.T) {
	if got := HandsOf(perform); !reflect.DeepEqual(got, []int{1, 2}) {
		t.Fatalf("got %v", got)
	}
	one := &Perform{Notes: []Note{{StartMs: 0, EndMs: 1, Pitch: 60, Staff: ip(1)}}}
	some := &Perform{Notes: []Note{{StartMs: 0, EndMs: 1, Pitch: 60, Staff: ip(1)}, {StartMs: 0, EndMs: 1, Pitch: 40}}}
	if HandsOf(one) != nil || HandsOf(some) != nil || HandsOf(nil) != nil {
		t.Fatal("no choice of hands expected")
	}
}

func TestSheetIsWhatThePageFollows(t *testing.T) {
	b, _ := json.Marshal(SheetOf(perform))
	want := `{"barsMs":[0,1000,2000],"measures":[1,2],"notes":[[0,500,72,1,0,"zn1"],[5,5,60,1,0,""],[5,9,200,1,0,""],[1000,1900,48,2,1,"zn2",["zn3"]]],"hands":[1,2],"tempo":null,"writtenTempo":null,"style":"musical","durationMs":2000}`
	if string(b) != want {
		t.Fatalf("got  %s\nwant %s", b, want)
	}
}

func TestANoteEndingAsTheNextOfItsPitchBeginsIsReleasedFirst(t *testing.T) {
	// Zeus leaves no gap for a key to lift (that is the instrument's business), so an end and a
	// beginning of the same pitch can share a millisecond: every device is sent the release first.
	p := &Perform{Notes: []Note{{StartMs: 500, EndMs: 1000, Pitch: 60, Velocity: 60}, {StartMs: 0, EndMs: 500, Pitch: 60, Velocity: 60}}}
	got := Events(p)
	if len(got) != 4 || got[1].Kind != Off || got[1].Time != 0.5 || got[2].Kind != On || got[2].Time != 0.5 {
		t.Fatalf("got %v", got)
	}
}

func TestThePiecesOfAnOrnamentShareAFigureNumber(t *testing.T) {
	// Zeus's inverted mordent in "Gute Nacht", bar 5: three performed notes on one printed note.
	p := &Perform{Notes: []Note{
		{StartMs: 11494, EndMs: 11782, Pitch: 65, Velocity: 48, Staff: ip(1), ScoreNoteID: "zn407"},
		{StartMs: 11809.2, EndMs: 11879.2, Pitch: 64, Velocity: 45, Staff: ip(1), ScoreNoteID: "zn408", Ornament: "inverted-mordent"},
		{StartMs: 11879.2, EndMs: 11949.2, Pitch: 65, Velocity: 45, Staff: ip(1), ScoreNoteID: "zn408", Ornament: "inverted-mordent"},
		{StartMs: 11949.2, EndMs: 12093.4, Pitch: 64, Velocity: 45, Staff: ip(1), ScoreNoteID: "zn408", Ornament: "inverted-mordent"},
		{StartMs: 13000, EndMs: 13100, Pitch: 70, Velocity: 45, Staff: ip(1), ScoreNoteID: "zn500", Ornament: "trill-mark"},
	}}
	got := Events(p)
	figs := map[int]int{}
	for _, e := range got {
		if e.Kind == On {
			figs[e.Figure]++
		}
	}
	if figs[0] != 1 || figs[1] != 3 || figs[2] != 1 || len(figs) != 3 {
		t.Fatalf("figures by number: %v", figs)
	}
	b, _ := json.Marshal(got[2]) // the first E of the mordent
	if string(b) != `[11.8092,"on",64,45,1,1]` {
		t.Fatalf("wire form %s", b)
	}
}
