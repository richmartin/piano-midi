package smf

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"piano/internal/music"
)

// --- building small files by hand, so each test shows the bytes it is about ---------------------

// vlq is a MIDI variable-length number.
func vlq(n int) []byte {
	out := []byte{byte(n & 0x7f)}
	for n >>= 7; n > 0; n >>= 7 {
		out = append([]byte{byte(n&0x7f) | 0x80}, out...)
	}
	return out
}

// msg is one track event: a delta time in ticks, then its bytes as they stand in the file.
func msg(delta int, b ...byte) []byte { return append(vlq(delta), b...) }

func tempo(delta, usPerBeat int) []byte {
	return msg(delta, 0xff, 0x51, 3, byte(usPerBeat>>16), byte(usPerBeat>>8), byte(usPerBeat))
}

var endOfTrack = msg(0, 0xff, 0x2f, 0)

func chunk(name string, body []byte) []byte {
	out := append([]byte(name), 0, 0, 0, 0)
	binary.BigEndian.PutUint32(out[4:], uint32(len(body)))
	return append(out, body...)
}

func track(msgs ...[]byte) []byte { return chunk("MTrk", bytes.Join(msgs, nil)) }

func file(format, division int, tracks ...[]byte) []byte {
	head := make([]byte, 6)
	binary.BigEndian.PutUint16(head[0:], uint16(format))
	binary.BigEndian.PutUint16(head[2:], uint16(len(tracks)))
	binary.BigEndian.PutUint16(head[4:], uint16(division))
	return append(chunk("MThd", head), bytes.Join(tracks, nil)...)
}

type brief struct {
	Kind string
	Time float64
	A, B int
}

func briefs(ev []music.Event) []brief {
	out := make([]brief, len(ev))
	for i, e := range ev {
		out[i] = brief{e.Kind, e.Time, e.A, e.B}
	}
	return out
}

func mustLoad(t *testing.T, data []byte) ([]music.Event, float64) {
	t.Helper()
	ev, d, err := Load(data)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return ev, d
}

func wantEvents(t *testing.T, got []music.Event, want []brief) {
	t.Helper()
	g := briefs(got)
	if len(g) != len(want) {
		t.Fatalf("got %d events %v, want %d %v", len(g), g, len(want), want)
	}
	for i := range want {
		if g[i].Kind != want[i].Kind || g[i].A != want[i].A || g[i].B != want[i].B ||
			math.Abs(g[i].Time-want[i].Time) > 1e-9 {
			t.Errorf("event %d: got %v, want %v", i, g[i], want[i])
		}
	}
}

// --- the Python tests, ported -------------------------------------------------------------------

// What pianod's save writes (one track, 480 ticks a beat, 120 bpm) comes back as it went in.
func TestASavedPerformanceComesBack(t *testing.T) {
	data := file(0, 480, track(
		msg(0, 0xff, 0x03, 9, 'r', 'o', 'u', 'n', 'd', 't', 'r', 'i', 'p'),
		tempo(0, 500000),
		msg(0, 0xb0, 64, 100),
		msg(0, 0x90, 60, 80),
		msg(480, 0x80, 60, 0),
		msg(0, 0x90, 64, 127),
		msg(384, 0xb0, 64, 0),
		msg(96, 0x80, 64, 0),
		endOfTrack))
	ev, d := mustLoad(t, data)
	wantEvents(t, ev, []brief{
		{music.CC, 0, 64, 100}, {music.On, 0, 60, 80}, {music.Off, 0.5, 60, 0},
		{music.On, 0.5, 64, 127}, {music.CC, 0.9, 64, 0}, {music.Off, 1.0, 64, 0}})
	if math.Abs(d-1.0) > 1e-9 {
		t.Errorf("duration %v, want 1", d)
	}
	for _, e := range ev {
		if e.Staff != 0 {
			t.Errorf("a recording does not know its hands, yet %v has a staff", e)
		}
	}
}

func TestNoteOnVelocityZeroIsOff(t *testing.T) {
	ev, _ := mustLoad(t, file(0, 480, track(msg(0, 0x90, 60, 70), msg(480, 0x90, 60, 0), endOfTrack)))
	wantEvents(t, ev, []brief{{music.On, 0, 60, 70}, {music.Off, 0.5, 60, 0}})
}

func TestOnlyPianoCCsSurvive(t *testing.T) {
	ev, _ := mustLoad(t, file(0, 480, track(
		msg(0, 0xb0, 64, 90),
		msg(0, 0xb0, 7, 100), // channel volume: dropped
		msg(0, 0xc0, 5),      // program change: dropped
		msg(0, 0xb0, 66, 127),
		msg(0, 0xb0, 67, 1),
		msg(0, 0xe0, 0, 64),  // pitch bend
		msg(0, 0xa0, 60, 10), // key pressure
		msg(0, 0xd0, 10),     // channel pressure
		endOfTrack)))
	wantEvents(t, ev, []brief{{music.CC, 0, 64, 90}, {music.CC, 0, 66, 127}, {music.CC, 0, 67, 1}})
}

// BALLADE2.MID, FEUX.MID, MAZEPPA.MID carry a key signature with mode 255, which is nonsense; the
// piano has no use for key signatures at all, so the piece must still play.
func TestAnUndecodableKeySignatureStillPlays(t *testing.T) {
	ev, _ := mustLoad(t, file(0, 480, track(
		msg(0, 0xff, 0x59, 2, 0xfd, 0xff),
		msg(0, 0x90, 60, 70), msg(480, 0x80, 60, 0), endOfTrack)))
	wantEvents(t, ev, []brief{{music.On, 0, 60, 70}, {music.Off, 0.5, 60, 0}})
}

// --- the format ---------------------------------------------------------------------------------

func TestRunningStatus(t *testing.T) {
	// The second and third events leave out the status byte and reuse 0x90. A meta event in
	// between does not disturb it.
	ev, _ := mustLoad(t, file(0, 480, track(
		msg(0, 0x90, 60, 70),
		msg(240, 62, 71),
		msg(0, 0xff, 0x01, 2, 'h', 'i'),
		msg(240, 60, 0),
		endOfTrack)))
	wantEvents(t, ev, []brief{{music.On, 0, 60, 70}, {music.On, 0.25, 62, 71}, {music.Off, 0.5, 60, 0}})
}

func TestTempoMap(t *testing.T) {
	// 480 ticks a beat. One beat at the default 120 bpm (0.5 s), then 60 bpm: the next beat
	// takes a second, then 240 bpm: the beat after takes a quarter.
	ev, d := mustLoad(t, file(0, 480, track(
		msg(0, 0x90, 60, 70),
		msg(480, 0x80, 60, 0),
		tempo(0, 1000000),
		msg(480, 0x90, 62, 70),
		tempo(0, 250000),
		msg(480, 0x80, 62, 0),
		endOfTrack)))
	wantEvents(t, ev, []brief{{music.On, 0, 60, 70}, {music.Off, 0.5, 60, 0},
		{music.On, 1.5, 62, 70}, {music.Off, 1.75, 62, 0}})
	if math.Abs(d-1.75) > 1e-9 {
		t.Errorf("duration %v, want 1.75", d)
	}
}

func TestFormat1MergesTracksUnderOneTempoMap(t *testing.T) {
	// The tempo lives in the first track and governs the notes of the others.
	conductor := track(tempo(0, 1000000), tempo(960, 500000), endOfTrack)
	right := track(msg(0, 0x90, 72, 80), msg(480, 0x80, 72, 0), msg(960, 0x90, 74, 80), msg(480, 0x80, 74, 0), endOfTrack)
	left := track(msg(0, 0x91, 48, 60), msg(1920, 0x81, 48, 0), endOfTrack)
	ev, d := mustLoad(t, file(1, 480, conductor, right, left))
	wantEvents(t, ev, []brief{
		{music.On, 0, 72, 80}, {music.On, 0, 48, 60}, {music.Off, 1, 72, 0},
		{music.On, 2.5, 74, 80}, {music.Off, 3, 74, 0}, {music.Off, 3, 48, 0}})
	if math.Abs(d-3) > 1e-9 {
		t.Errorf("duration %v, want 3", d)
	}
}

func TestEveryChannelIsFoldedTogether(t *testing.T) {
	ev, _ := mustLoad(t, file(0, 480, track(
		msg(0, 0x93, 60, 70), msg(0, 0x9f, 64, 70), msg(0, 0xb5, 64, 127),
		msg(480, 0x83, 60, 0), msg(0, 0x8f, 64, 0), endOfTrack)))
	wantEvents(t, ev, []brief{{music.CC, 0, 64, 127}, {music.On, 0, 60, 70}, {music.On, 0, 64, 70},
		{music.Off, 0.5, 60, 0}, {music.Off, 0.5, 64, 0}})
}

func TestAtOneInstantReleasePedalThenStrike(t *testing.T) {
	ev, _ := mustLoad(t, file(0, 480, track(
		msg(0, 0x90, 60, 70),
		msg(480, 0x90, 62, 70), msg(0, 0xb0, 64, 127), msg(0, 0x80, 60, 0),
		msg(480, 0x80, 62, 0), endOfTrack)))
	wantEvents(t, ev, []brief{{music.On, 0, 60, 70}, {music.Off, 0.5, 60, 0}, {music.CC, 0.5, 64, 127},
		{music.On, 0.5, 62, 70}, {music.Off, 1, 62, 0}})
}

// The duration is where the file ends, which can be after its last note: the Python reader counts
// every message's time, the closing end-of-track included, and so do we.
func TestDurationRunsToTheEndOfTheFile(t *testing.T) {
	data := file(0, 480, track(msg(0, 0x90, 60, 70), msg(480, 0x80, 60, 0), msg(960, 0xff, 0x2f, 0)))
	ev, d := mustLoad(t, data)
	if math.Abs(d-1.5) > 1e-9 {
		t.Errorf("duration %v, want 1.5 (the end of the track)", d)
	}
	if last := music.Duration(ev); math.Abs(last-0.5) > 1e-9 {
		t.Errorf("last event at %v, want 0.5", last)
	}
	only, err := Duration(data)
	if err != nil || only != d {
		t.Errorf("Duration = %v, %v; want %v", only, err, d)
	}
}

func TestSysexAndUnknownChunksAreSteppedOver(t *testing.T) {
	data := file(0, 480,
		track(msg(0, 0xf0, 3, 0x43, 0x10, 0xf7), msg(0, 0x90, 60, 70), msg(0, 0xf7, 2, 0x01, 0x02),
			msg(480, 0x80, 60, 0), endOfTrack))
	// A chunk that is not a track, between the header and the track: the format says skip it.
	data = append(append(append([]byte{}, data[:14]...), chunk("XFIH", []byte{1, 2, 3})...), data[14:]...)
	ev, _ := mustLoad(t, data)
	wantEvents(t, ev, []brief{{music.On, 0, 60, 70}, {music.Off, 0.5, 60, 0}})
}

func TestJunkMetaEventsAreIgnored(t *testing.T) {
	ev, _ := mustLoad(t, file(0, 480, track(
		msg(0, 0xff, 0x7b, 4, 1, 2, 3, 4), // a meta type nobody defined
		msg(0, 0xff, 0x51, 1, 9),          // a tempo too short to be one: the tempo stays as it was
		msg(0, 0xff, 0x58, 0),             // an empty time signature
		msg(0, 0x90, 60, 70), msg(480, 0x80, 60, 0), endOfTrack)))
	wantEvents(t, ev, []brief{{music.On, 0, 60, 70}, {music.Off, 0.5, 60, 0}})
}

// --- files that are not right -------------------------------------------------------------------

func TestATruncatedFinalTrackGivesWhatWasRead(t *testing.T) {
	whole := file(0, 480, track(msg(0, 0x90, 60, 70), msg(480, 0x80, 60, 0), msg(480, 0x90, 62, 70),
		msg(480, 0x80, 62, 0), endOfTrack))
	for _, cut := range []int{1, 4, 5, 6, 9} { // into the end-of-track, the last note-off, and beyond
		ev, d, err := Load(whole[:len(whole)-cut])
		if err != nil {
			t.Fatalf("cut %d: %v", cut, err)
		}
		if len(ev) == 0 || ev[0] != (music.Event{Kind: music.On, A: 60, B: 70}) {
			t.Errorf("cut %d: events %v", cut, ev)
		}
		if d != music.Duration(ev) {
			t.Errorf("cut %d: duration %v but the last event is at %v", cut, d, music.Duration(ev))
		}
	}
}

func TestAMissingFinalTrackGivesTheOthers(t *testing.T) {
	// The header promises two tracks and the file stops after one.
	data := file(1, 480, track(msg(0, 0x90, 60, 70), msg(480, 0x80, 60, 0), endOfTrack), nil)
	ev, _ := mustLoad(t, data)
	wantEvents(t, ev, []brief{{music.On, 0, 60, 70}, {music.Off, 0.5, 60, 0}})
}

func TestFilesThatCannotBeRead(t *testing.T) {
	note := track(msg(0, 0x90, 60, 70), msg(480, 0x80, 60, 0), endOfTrack)
	cases := []struct {
		name string
		data []byte
		want string // a piece of the message
	}{
		{"empty", nil, "not a MIDI file"},
		{"not midi", []byte("RIFF....WAVEfmt and so on"), "not a MIDI file"},
		{"header cut short", file(0, 480, note)[:11], "header"},
		{"SMPTE division", file(0, 0xe728, note), "SMPTE"},
		{"no ticks", file(0, 0, note), "ticks"},
		{"format 2", file(2, 480, note, note), "format 2"},
		{"format 7", file(7, 480, note), "format 7"},
		{"no tracks", file(0, 480), "nothing"},
		{"nothing but text", file(0, 480, track(msg(0, 0xff, 0x01, 2, 'h', 'i'), endOfTrack)), "nothing"},
		{"truncated before any event", file(0, 480, note)[:24], "nothing"},
		{"data before any status", file(0, 480, track(msg(0, 60, 70), endOfTrack)), "nothing"},
	}
	for _, c := range cases {
		ev, d, err := Load(c.data)
		if err == nil {
			t.Errorf("%s: no error (events %v, duration %v)", c.name, ev, d)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %q does not mention %q", c.name, err, c.want)
		}
		if _, err := Duration(c.data); err == nil {
			t.Errorf("%s: Duration gave no error", c.name)
		}
	}
}

// Whatever bytes arrive, Load answers or refuses; it never panics or runs away.
func TestNoPrefixOrCorruptionPanics(t *testing.T) {
	whole, err := os.ReadFile(filepath.Join("testdata", "Ragamuffin (Ireland) Ireland DA.mid"))
	if err != nil {
		t.Fatal(err)
	}
	for n := 0; n < len(whole); n += 37 {
		Load(whole[:n])
	}
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 300; i++ {
		bad := append([]byte{}, whole...)
		for j := 0; j < 5; j++ {
			bad[r.Intn(len(bad))] = byte(r.Intn(256))
		}
		Load(bad)
	}
}

// --- real files, against the Python -------------------------------------------------------------

// expectation is what pianod's smf.load (Python, mido) made of a file: testdata/expect.py.
type expectation struct {
	Events   int     `json:"events"`
	Notes    int     `json:"notes"`
	Duration float64 `json:"duration"`
	Last     float64 `json:"last"`
	Error    string  `json:"error"`
}

func compare(t *testing.T, path string, want expectation) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ev, d, err := Load(data)
	name := filepath.Base(path)
	if want.Error != "" {
		// The Python refuses the whole file where we may keep what could be read; nothing to compare.
		t.Logf("%s: the Python could not read it (%s); here: %d events, err %v", name, want.Error, len(ev), err)
		return
	}
	if err != nil {
		t.Errorf("%s: %v", name, err)
		return
	}
	notes := 0
	for i, e := range ev {
		if e.Kind == music.On {
			notes++
		}
		if i > 0 && e.Time < ev[i-1].Time {
			t.Errorf("%s: event %d is before the one ahead of it", name, i)
			break
		}
	}
	if notes != want.Notes || len(ev) != want.Events {
		t.Errorf("%s: %d notes in %d events, the Python has %d in %d", name, notes, len(ev), want.Notes, want.Events)
	}
	if math.Abs(d-want.Duration) > 0.010 {
		t.Errorf("%s: duration %.4f, the Python has %.4f", name, d, want.Duration)
	}
	if last := music.Duration(ev); math.Abs(last-want.Last) > 0.010 {
		t.Errorf("%s: last event at %.4f, the Python has %.4f", name, last, want.Last)
	}
}

func TestTheRepoFilesMatchThePython(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "expect.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]expectation
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if len(want) != 3 {
		t.Fatalf("expect.json has %d files, want the three from the repo's test/", len(want))
	}
	for name, w := range want {
		compare(t, filepath.Join("testdata", name), w)
	}
}

// Thirty of the published library's files, different ones every run, read by both programs.
func TestALibrarySampleMatchesThePython(t *testing.T) {
	const dir = "/var/www/piano.fam-mart.in/midi-files"
	files, _ := filepath.Glob(filepath.Join(dir, "*.mid"))
	if len(files) == 0 {
		t.Skipf("no library at %s", dir)
	}
	python, err := filepath.Abs(filepath.Join("..", "..", "..", ".venv", "bin", "python"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(python); err != nil {
		t.Skipf("no Python to compare with: %v", err)
	}
	rand.Shuffle(len(files), func(i, j int) { files[i], files[j] = files[j], files[i] })
	files = files[:min(30, len(files))]
	out, err := exec.Command(python, append([]string{filepath.Join("testdata", "expect.py")}, files...)...).Output()
	if err != nil {
		t.Fatalf("running the Python reader: %v", err)
	}
	var want map[string]expectation
	if err := json.Unmarshal(out, &want); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		w, ok := want[filepath.Base(f)]
		if !ok {
			t.Errorf("the Python said nothing about %s", f)
			continue
		}
		compare(t, f, w)
	}
}
