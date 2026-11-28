package music

import "testing"

func ons(vs ...int) []Event {
	var ev []Event
	for i, v := range vs {
		ev = append(ev, Event{Kind: On, Time: float64(i), A: 60, B: v}, Event{Kind: Off, Time: float64(i) + 0.5, A: 60})
	}
	return ev
}

func velocities(ev []Event) []int {
	var out []int
	for _, e := range ev {
		if e.Kind == On {
			out = append(out, e.B)
		}
	}
	return out
}

func spread(n, lo, hi int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = lo + (hi-lo)*i/(n-1)
	}
	return out
}

func TestARecordingsOwnSpreadIsLaidOnTheScale(t *testing.T) {
	for _, c := range []struct {
		name         string
		in           []int
		soft, loud   int // where its 5th and 95th percentile land, within 2
		softest, top int // bounds on the extremes
	}{
		{"a quiet roll transfer (20-50) is lifted and opened out", spread(101, 20, 50), 30, 102, 1, 127},
		{"a file living at the top (90-120) is brought down", spread(101, 90, 120), 30, 102, 1, 127},
		{"a wide file (5-125) is drawn in", spread(101, 5, 125), 30, 102, 20, 112},
		{"a file already on the scale is left about where it was", spread(101, 26, 106), 30, 102, 20, 112},
	} {
		got := velocities(Normalise(ons(c.in...)))
		s, l := got[len(got)*5/100], got[len(got)*95/100]
		if s < c.soft-2 || s > c.soft+2 || l < c.loud-2 || l > c.loud+2 {
			t.Errorf("%s: soft end %d, loud end %d; want about %d and %d", c.name, s, l, c.soft, c.loud)
		}
		if got[0] < c.softest || got[len(got)-1] > c.top {
			t.Errorf("%s: extremes %d..%d outside %d..%d", c.name, got[0], got[len(got)-1], c.softest, c.top)
		}
		for i := 1; i < len(got); i++ {
			if got[i] < got[i-1] {
				t.Fatalf("%s: louder notes must stay louder", c.name)
			}
		}
	}
}

func TestANarrowFileIsNotBlownUpAndAFlatOnePlaysInTheMiddle(t *testing.T) {
	got := velocities(Normalise(ons(spread(101, 60, 70)...)))
	if s, l := got[5], got[95]; l-s > 30 || l-s < 24 { // 9 wide, three times: 27
		t.Fatalf("a 10-wide file became %d wide", l-s)
	}
	for _, v := range velocities(Normalise(ons(100, 100, 100))) {
		if v != 66 {
			t.Fatalf("a flat file plays at %d, want the middle (66)", v)
		}
	}
}

func TestOnlyTheStrikesChangeAndTheInputIsLeftAlone(t *testing.T) {
	in := append(ons(20, 50), Event{Kind: CC, Time: 0.2, A: 64, B: 127})
	before := append([]Event(nil), in...)
	out := Normalise(in)
	for i := range in {
		if in[i] != before[i] {
			t.Fatal("the input was changed")
		}
		if out[i].Kind != On && out[i] != in[i] {
			t.Fatalf("a %s event was changed: %v", out[i].Kind, out[i])
		}
		if out[i].Time != in[i].Time || out[i].A != in[i].A {
			t.Fatal("a strike's time or note was changed")
		}
	}
	if len(Normalise(nil)) != 0 {
		t.Fatal("nothing in, nothing out")
	}
}
