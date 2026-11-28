package hub

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

var pieces = map[string]Piece{
	"file-id-000001": {ID: "file-id-000001", Title: "Prelude", Composer: "Bach", Duration: 60},
	"file-id-000002": {ID: "file-id-000002", Title: "Nocturne", Composer: "Chopin", Duration: 90},
	"score-elise":    {ID: "score-elise", Title: "Für Elise", Composer: "Beethoven", Duration: 100, Hands: []int{1, 2}, Sheet: true},
}

type fixture struct {
	*Hub
	now  time.Time
	cmds <-chan []byte
	t    *testing.T
}

func newHub(t *testing.T) *fixture {
	f := &fixture{now: time.Unix(1_800_000_000, 0), t: t}
	f.Hub = New(func(id string) (Piece, error) {
		p, ok := pieces[id]
		if !ok {
			return Piece{}, errors.New("no such work " + id)
		}
		return p, nil
	}, func() time.Time { return f.now })
	return f
}

// connect brings a device up and swallows its hello.
func (f *fixture) connect(id, kind, owner string) func() {
	f.t.Helper()
	cmds, done, err := f.Connect(id, kind, "Test "+kind, owner)
	if err != nil {
		f.t.Fatal(err)
	}
	f.cmds = cmds
	if c := f.next(); c["cmd"] != "hello" {
		f.t.Fatalf("first command %v, want hello", c)
	}
	return done
}

func (f *fixture) next() map[string]any {
	f.t.Helper()
	select {
	case b := <-f.cmds:
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			f.t.Fatal(err)
		}
		return m
	case <-time.After(time.Second):
		f.t.Fatal("no command sent to the device")
		return nil
	}
}

func (f *fixture) none() {
	f.t.Helper()
	select {
	case b := <-f.cmds:
		f.t.Fatalf("unexpected command %s", b)
	default:
	}
}

func (f *fixture) report(id, owner string, st State) {
	f.t.Helper()
	if err := f.Report(id, owner, st); err != nil {
		f.t.Fatal(err)
	}
}

func sp(s string) *string { return &s }

func TestTheGrandIsAlwaysListedFirstReadyOrOff(t *testing.T) {
	f := newHub(t)
	got := f.Targets("anna")
	if len(got) != 1 || got[0].ID != Grand || got[0].Ready || got[0].Kind != "grand" {
		t.Fatalf("with nothing connected: %+v", got)
	}
	done := f.connect(Grand, "grand", "")
	f.connect("tab-1", "speakers", "anna")
	f.connect("tab-9", "midi", "ben")
	got = f.Targets("anna")
	if len(got) != 2 || !got[0].Ready || got[0].ID != Grand || got[1].ID != "tab-1" {
		t.Fatalf("anna sees %+v", got) // the grand, and her own browser; not ben's
	}
	done()
	if f.Targets("anna")[0].Ready {
		t.Fatal("the grand is off once its stream closes")
	}
}

func TestPlayLoadsThePieceOnTheDeviceAndTheQueueMovesOnWhenItEnds(t *testing.T) {
	f := newHub(t)
	f.connect(Grand, "grand", "")
	if err := f.Play(Grand, "anna", []string{"file-id-000001", "score-elise"}, PlayOptions{}); err != nil {
		t.Fatal(err)
	}
	c := f.next()
	if c["cmd"] != "load" || c["piece"] != "file-id-000001" || c["events"] != "/api/pieces/file-id-000001/events" ||
		c["play"] != true || c["title"] != "Prelude" || c["hands"] != nil || c["speed"] != 1.0 {
		t.Fatalf("load: %v", c)
	}
	f.report(Grand, "", State{Piece: sp("file-id-000001"), Playing: true, Pos: 10, Duration: 60, Speed: 1, Volume: 100, N: int(c["n"].(float64))})
	f.now = f.now.Add(5 * time.Second)
	st, _ := f.StateOf(Grand, "anna")
	if st.ID != "file-id-000001" || !st.Playing || st.Pos != 15 || st.Len != 60 || st.Index != 0 || st.Count != 2 ||
		st.NextTitle != "Für Elise" || !st.Ready || st.Target != Grand || st.Sheet {
		t.Fatalf("state: %+v", st) // the position is carried forward from the report
	}
	f.report(Grand, "", State{Piece: sp("file-id-000001"), Pos: 60, Duration: 60, Speed: 1, Volume: 100, Ended: true})
	c = f.next()
	if c["cmd"] != "load" || c["piece"] != "score-elise" {
		t.Fatalf("after the first ends: %v", c)
	}
	st, _ = f.StateOf(Grand, "anna")
	if st.Index != 1 || !st.Sheet || len(st.Hands) != 2 || len(st.PlayingHands) != 2 {
		t.Fatalf("second piece: %+v", st)
	}
	f.report(Grand, "", State{Piece: sp("score-elise"), Pos: 100, Duration: 100, Speed: 1, Ended: true})
	if c = f.next(); c["cmd"] != "stop" {
		t.Fatalf("at the end of the queue: %v", c)
	}
	if st, _ = f.StateOf(Grand, "anna"); st.ID != "" || st.Count != 0 {
		t.Fatalf("after the queue: %+v", st)
	}
}

func TestKeySpeedAndHandsGoToTheDeviceAndAreForgottenWithThePiece(t *testing.T) {
	f := newHub(t)
	f.connect(Grand, "grand", "")
	two, half := 2, 0.5
	if err := f.Play(Grand, "anna", []string{"score-elise", "file-id-000001"}, PlayOptions{Transpose: &two, Speed: &half, Hands: []int{2}}); err != nil {
		t.Fatal(err)
	}
	c := f.next()
	if c["transpose"] != 2.0 || c["speed"] != 0.5 || len(c["hands"].([]any)) != 1 {
		t.Fatalf("a piece can start in its key, at its speed, with one hand: %v", c)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(f.Transpose(Grand, "anna", -3))
	if c = f.next(); c["cmd"] != "set" || c["transpose"] != -3.0 {
		t.Fatalf("%v", c)
	}
	must(f.Speed(Grand, "anna", 1.5))
	f.next()
	must(f.Hands(Grand, "anna", []int{1}))
	if c = f.next(); c["cmd"] != "set" || len(c["hands"].([]any)) != 1 {
		t.Fatalf("%v", c)
	}
	must(f.Volume(Grand, "anna", 64))
	f.next()
	for name, err := range map[string]error{
		"transpose": f.Transpose(Grand, "anna", 13), "speed": f.Speed(Grand, "anna", 0.1),
		"hands none": f.Hands(Grand, "anna", nil), "hands other": f.Hands(Grand, "anna", []int{3}),
		"volume": f.Volume(Grand, "anna", 200), "seek": f.Seek(Grand, "anna", -1),
	} {
		if err == nil {
			t.Fatalf("%s out of range was accepted", name)
		}
	}
	f.none()
	must(f.Next(Grand, "anna"))
	c = f.next()
	if c["piece"] != "file-id-000001" || c["transpose"] != 0.0 || c["speed"] != 1.0 || c["hands"] != nil {
		t.Fatalf("another piece starts as written: %v", c)
	}
	if err := f.Hands(Grand, "anna", []int{1}); err == nil || !strings.Contains(err.Error(), "no hands") {
		t.Fatalf("a recording has no hands to choose: %v", err)
	}
	must(f.Prev(Grand, "anna"))
	if c = f.next(); c["piece"] != "score-elise" {
		t.Fatalf("%v", c)
	}
}

func TestTransportCommandsAndWhatIsRefused(t *testing.T) {
	f := newHub(t)
	if err := f.Play(Grand, "anna", []string{"file-id-000001"}, PlayOptions{}); err == nil || !strings.Contains(err.Error(), "off") {
		t.Fatalf("a device that is off cannot play: %v", err)
	}
	f.connect(Grand, "grand", "")
	if err := f.Play(Grand, "anna", []string{"file-id-999999"}, PlayOptions{}); err == nil || !strings.Contains(err.Error(), "no such work") {
		t.Fatalf("%v", err)
	}
	if err := f.Play(Grand, "anna", nil, PlayOptions{}); err == nil {
		t.Fatal("nothing to play was accepted")
	}
	if err := f.Toggle(Grand, "anna"); err == nil {
		t.Fatal("toggle with nothing loaded was accepted")
	}
	f.none()
	_ = f.Play(Grand, "anna", []string{"file-id-000001"}, PlayOptions{})
	n := f.next()["n"].(float64)
	f.report(Grand, "", State{Piece: sp("file-id-000001"), Playing: true, Pos: 1, Duration: 60, Speed: 1, N: int(n)})
	_ = f.Toggle(Grand, "anna")
	if c := f.next(); c["cmd"] != "pause" {
		t.Fatalf("%v", c)
	}
	f.report(Grand, "", State{Piece: sp("file-id-000001"), Playing: false, Pos: 2, Duration: 60, Speed: 1})
	_ = f.Toggle(Grand, "anna")
	if c := f.next(); c["cmd"] != "play" {
		t.Fatalf("%v", c)
	}
	_ = f.Seek(Grand, "anna", 30)
	if c := f.next(); c["cmd"] != "seek" || c["t"] != 30.0 {
		t.Fatalf("%v", c)
	}
	_ = f.Stop(Grand, "anna")
	if c := f.next(); c["cmd"] != "stop" {
		t.Fatalf("%v", c)
	}
}

func TestABrowserDeviceIsItsOwnersAlone(t *testing.T) {
	f := newHub(t)
	f.connect("tab-1", "speakers", "anna")
	if err := f.Play("tab-1", "ben", []string{"file-id-000001"}, PlayOptions{}); err == nil {
		t.Fatal("ben played on anna's browser")
	}
	if _, err := f.StateOf("tab-1", "ben"); err == nil {
		t.Fatal("ben saw anna's browser")
	}
	if err := f.Report("tab-1", "ben", State{}); err == nil {
		t.Fatal("ben reported for anna's browser")
	}
	if _, _, err := f.Connect(Grand, "speakers", "x", "anna"); err == nil {
		t.Fatal("a browser claimed to be the grand")
	}
	if err := f.Play("tab-1", "anna", []string{"file-id-000002"}, PlayOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestSubscribersHearEveryChange(t *testing.T) {
	f := newHub(t)
	states, cancel, err := f.Subscribe(Grand, "anna")
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if st := <-states; st.Ready || st.Type != "state" {
		t.Fatalf("first: %+v", st)
	}
	f.connect(Grand, "grand", "")
	if st := <-states; !st.Ready {
		t.Fatalf("after connecting: %+v", st)
	}
	_ = f.Play(Grand, "anna", []string{"file-id-000002"}, PlayOptions{})
	if st := <-states; st.Title != "Nocturne" {
		t.Fatalf("after play: %+v", st)
	}
	f.report(Grand, "", State{Piece: sp("file-id-000002"), Playing: true, Pos: 3, Duration: 90, Speed: 1,
		Error: sp("the piano is resting until 07:00"), Device: json.RawMessage(`{"curfew":true}`)})
	st := <-states
	if st.Error != "the piano is resting until 07:00" || string(st.Device) != `{"curfew":true}` || !st.Playing {
		t.Fatalf("a device's own facts and refusals reach the page: %+v", st)
	}
}

func TestABrowserThatHasGoneIsForgottenOnceNobodyWatchesIt(t *testing.T) {
	f := newHub(t)
	done := f.connect("tab-1", "speakers", "anna")
	_, cancel, err := f.Subscribe("tab-1", "anna")
	if err != nil {
		t.Fatal(err)
	}
	done()
	if st, err := f.StateOf("tab-1", "anna"); err != nil || st.Ready {
		t.Fatalf("while its page still watches it is there, and off: %+v %v", st, err)
	}
	cancel()
	if _, err := f.StateOf("tab-1", "anna"); err == nil {
		t.Fatal("still known after everyone left")
	}
}

// What was played and for how long is kept elsewhere (the history): it is told every state the
// pages are told, of every target, and whose device it is.
func TestOnStateIsToldEveryChangeOfEveryTargetAndWhoseItIs(t *testing.T) {
	f := newHub(t)
	type told struct {
		owner string
		s     PageState
	}
	var got []told
	f.OnState = func(owner string, s PageState) { got = append(got, told{owner, s}) }
	f.connect(Grand, "grand", "")
	done := f.connect("tab-1", "speakers", "anna")
	if len(got) != 2 || got[0].s.Target != Grand || got[0].owner != "" || got[1].s.Target != "tab-1" || got[1].owner != "anna" {
		t.Fatalf("on connecting: %+v", got)
	}
	got = nil
	if err := f.Play("tab-1", "anna", []string{"file-id-000002"}, PlayOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].owner != "anna" || got[0].s.ID != "file-id-000002" || !got[0].s.Playing || got[0].s.Len != 90 {
		t.Fatalf("on playing: %+v", got)
	}
	f.now = f.now.Add(10 * time.Second)
	f.report("tab-1", "anna", State{Piece: sp("file-id-000002"), Playing: true, Pos: 10, Duration: 90})
	if len(got) != 2 || got[1].s.Pos != 10 {
		t.Fatalf("on a report: %+v", got)
	}
	done() // the tab closes: what was playing there is over, and that is told too
	if last := got[len(got)-1]; last.owner != "anna" || last.s.Playing || last.s.ID != "" || last.s.Ready {
		t.Fatalf("on leaving: %+v", last)
	}
}

func TestADeviceHoldingAPieceThatChangedIsSentItAgainWhereItWas(t *testing.T) {
	// The piano had a song loaded and paused when the song was performed again with its ornaments;
	// "carry on" then played the notes it already held, without them.
	f := newHub(t)
	f.connect(Grand, "grand", "")
	two := 2
	_ = f.Play(Grand, "anna", []string{"score-elise", "file-id-000001"}, PlayOptions{Transpose: &two, Hands: []int{2}})
	n := f.next()["n"].(float64)
	f.report(Grand, "", State{Piece: sp("score-elise"), Playing: true, Pos: 12, Duration: 100, Speed: 1, Transpose: 2, N: int(n)})
	_ = f.Pause(Grand, "anna")
	f.next()
	f.Refresh() // nothing changed: nothing sent
	f.none()
	was := pieces["score-elise"]
	defer func() { pieces["score-elise"] = was }()
	changed := was
	changed.Stamp, changed.Duration = "performed-again", 104
	pieces["score-elise"] = changed
	f.Refresh()
	c := f.next()
	if c["cmd"] != "load" || c["piece"] != "score-elise" || c["at"] != 12.0 || c["play"] != false || c["transpose"] != 2.0 ||
		len(c["hands"].([]any)) != 1 || c["duration"] != 104.0 {
		t.Fatalf("the piece again, where it was, paused, in its key with its hand: %v", c)
	}
	if st, _ := f.StateOf(Grand, "anna"); st.ID != "score-elise" || st.Index != 0 || st.Count != 2 {
		t.Fatalf("the queue is as it was: %+v", st)
	}
	f.Refresh() // and only once
	f.none()
}
