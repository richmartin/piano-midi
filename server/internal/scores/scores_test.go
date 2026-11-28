package scores

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"piano/internal/bars"
	"piano/internal/bars/barstest"
	"piano/internal/music"
	"piano/internal/pipeline"
)

var fakeBarpencil []string

func TestMain(m *testing.M) {
	fakeBarpencil = barstest.Fake()
	bars.Bin = fakeBarpencil
	os.Exit(m.Run())
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// says: the call failed, with those words in what the person is told.
func says(t *testing.T, err error, words string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), words) {
		t.Fatalf("wanted an error saying %q, got %v", words, err)
	}
}

func read(t *testing.T, path ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(path...))
	ok(t, err)
	return string(b)
}

func exists(path ...string) bool {
	_, err := os.Stat(filepath.Join(path...))
	return err == nil
}

func staff(n int) *int { return &n }

func f64(v float64) *float64 { return &v }

// perform is a performance of one or more notes: each (pitch, seconds long), one after another,
// in the right hand; with a second note in the left when two hands are wanted.
func perform(seconds ...float64) *music.Perform {
	p := &music.Perform{BarsMs: []float64{0}, TempoBpm: f64(60), Style: "musical"}
	at := 0.0
	for i, s := range seconds {
		p.Notes = append(p.Notes, music.Note{StartMs: at, EndMs: at + s*1000, Pitch: 60 + i, Velocity: 60})
		at += s * 1000
		p.BarsMs = append(p.BarsMs, at)
		p.MeasureMap = append(p.MeasureMap, music.MeasureRef{Index: i, Measure: float64(i + 1)})
	}
	p.DurationMs = at
	return p
}

// lied is the two-handed performance the sheet tests read: Zeus's, with an id on every note.
func lied() *music.Perform {
	return &music.Perform{
		Notes: []music.Note{
			{StartMs: 0, EndMs: 500, Pitch: 72, Velocity: 70, Measure: 1.0, Staff: staff(1), ScoreNoteID: "zn1"},
			{StartMs: 1000, EndMs: 1900, Pitch: 48, Velocity: 50, Measure: 2.0, Staff: staff(2), ScoreNoteID: "zn2", ScoreTiedIDs: []string{"zn3"}}},
		Pedals: []music.Pedal{{AtMs: 0, CC: 64, Value: 127}}, BarsMs: []float64{0, 1000, 2000},
		MeasureMap: []music.MeasureRef{{Index: 0, Measure: 1.0}, {Index: 1, Measure: 2.0}},
		TempoBpm:   f64(60), WrittenTempoBpm: f64(80), DurationMs: 2000, Style: "musical"}
}

const marked = `<score-partwise><note id="zn1"/></score-partwise>`

// store is a Store in a folder of its own, with a clock that moves a second at every look (so
// "the oldest" and "the newest" are never in doubt).
func store(t *testing.T, convert ConvertFunc) (*Store, string) {
	t.Helper()
	root := t.TempDir()
	return open(root, convert), root
}

func open(root string, convert ConvertFunc) *Store {
	s := New(root, convert)
	now := time.Unix(1_800_000_000, 0)
	s.Now = func() time.Time { now = now.Add(time.Second); return now }
	return s
}

func returning(seconds ...float64) ConvertFunc {
	return func(path, kind string, job *pipeline.Job, workdir string) (pipeline.Result, error) {
		return pipeline.Result{MusicXML: "<score-partwise/>", Perform: perform(seconds...)}, nil
	}
}

func upload(t *testing.T, s *Store, name, data string, meta Item) Record {
	t.Helper()
	rec, err := s.AddUpload(name, []byte(data), meta)
	ok(t, err)
	return rec
}

func only(t *testing.T, s *Store) Record {
	t.Helper()
	list := s.List()
	if len(list) != 1 {
		t.Fatalf("there are %d scores, not one", len(list))
	}
	return list[0]
}

func TestAFetchedScoreConvertsAndIsFiledUnderItsComposer(t *testing.T) {
	var seenKind, fetched string
	changed := 0
	s, root := store(t, func(path, kind string, job *pipeline.Job, workdir string) (pipeline.Result, error) {
		seenKind = kind
		if got := read(t, path); got != "<score-partwise/> from mutopia" {
			t.Errorf("the pipeline was given %q", got)
		}
		return pipeline.Result{MusicXML: "<score-partwise/>", Perform: perform(0.5, 0.5)}, nil
	})
	s.Accepts = []string{"xml", "mxl", "pdf"}
	s.Fetch = func(url string) ([]byte, error) { fetched = url; return []byte("<score-partwise/> from mutopia"), nil }
	s.Canonical = func(name string) string {
		if name == "F. F. Chopin" {
			return "Frédéric Chopin"
		}
		return name
	}
	s.OnChange = func() { changed++ }
	rec, err := s.AddItem(Item{Source: "mutopia", Ref: "1590", Title: "Nocturne Op. 9 No. 3", Composer: "F. F. Chopin",
		Formats: map[string]string{"pdf": "https://x/a.pdf", "mxl": "https://x/a.mxl", "mid": "https://x/a.mid"}, Page: "https://x"})
	ok(t, err)
	if rec.State != "queued" || rec.Input != "mxl" || fetched != "https://x/a.mxl" { // mxl before pdf: what it takes best
		t.Fatalf("queued as %+v from %s", rec, fetched)
	}
	if rec.ID != "score-nocturne-op-9-no-3" || rec.Composer != "Frédéric Chopin" || *rec.Ref != "1590" || *rec.Page != "https://x" || rec.Licence != nil {
		t.Fatalf("recorded as %+v", rec)
	}
	if !s.Step() || s.Step() {
		t.Fatal("one score, one step")
	}
	r := only(t, s)
	if seenKind != "mxl" || r.State != "ready" || *r.Duration != 1.0 || r.Source != "mutopia" || changed != 1 || r.Done == nil {
		t.Fatalf("after converting: %+v (kind %s, changed %d)", r, seenKind, changed)
	}
	if ready := s.Ready(); len(ready) != 1 || ready[0].ID != r.ID {
		t.Fatalf("ready: %v", ready)
	}
	if exists(root, "scores", r.ID+".mid") { // the server is not the piano: no MIDI is written for a performance
		t.Fatal("a MIDI file was written")
	}
	if got, found := s.Get(r.ID); !found || got.ID != r.ID {
		t.Fatal("Get doesn't find it")
	}
	if _, found := s.Get("score-nothing"); found {
		t.Fatal("Get finds what isn't there")
	}
}

func TestAFailedConversionIsKeptWithItsReasonAndCanRetry(t *testing.T) {
	calls := 0
	s, _ := store(t, func(path, kind string, job *pipeline.Job, workdir string) (pipeline.Result, error) {
		if calls++; calls == 1 {
			return pipeline.Result{}, &pipeline.Error{Message: "the reading was doubtful"}
		}
		return pipeline.Result{MusicXML: "<score-partwise/>", Perform: perform(1)}, nil
	})
	rec := upload(t, s, "Gymnopedie_1.pdf", "%PDF-1.4 ...", Item{Composer: "Erik Satie", Source: "mutopia"})
	if rec.Title != "Gymnopedie 1" || rec.Source != "upload" || rec.Composer != "Erik Satie" {
		t.Fatalf("uploaded as %+v", rec)
	}
	s.Step()
	r := only(t, s)
	if r.State != "failed" || !strings.Contains(*r.Error, "doubtful") || r.Done == nil {
		t.Fatalf("after failing: %+v", r)
	}
	_, err := s.Retry("score-nothing")
	says(t, err, "only a failed score can be tried again")
	again, err := s.Retry(r.ID)
	ok(t, err)
	if again.State != "queued" || again.Error != nil {
		t.Fatalf("retried as %+v", again)
	}
	s.Step()
	if r = only(t, s); r.State != "ready" || r.Error != nil {
		t.Fatalf("after the retry: %+v", r)
	}
	_, err = s.Retry(r.ID)
	says(t, err, "only a failed score")
}

func TestAPerformanceWithNothingToPlayFailsTheScore(t *testing.T) {
	silent := perform(1)
	silent.Notes[0].EndMs = 0 // a note with no length is never struck
	for words, made := range map[string]pipeline.Result{
		"the performance has no notes":         {MusicXML: "<score-partwise/>", Perform: silent},
		"the pipeline returned no performance": {MusicXML: "<score-partwise/>"},
	} {
		s, root := store(t, func(string, string, *pipeline.Job, string) (pipeline.Result, error) { return made, nil })
		upload(t, s, "x.pdf", "%PDF", Item{})
		s.Step()
		r := only(t, s)
		if r.State != "failed" || !strings.Contains(*r.Error, words) || exists(root, "scores", r.ID, "perform.json") {
			t.Fatalf("wanted %q, got %+v", words, r)
		}
	}
	s, _ := store(t, nil) // no pipeline at all is said, not crashed on
	upload(t, s, "x.pdf", "%PDF", Item{})
	s.Step()
	if r := only(t, s); r.State != "failed" || !strings.Contains(*r.Error, "no pipeline") {
		t.Fatalf("got %+v", r)
	}
	s, _ = store(t, func(string, string, *pipeline.Job, string) (pipeline.Result, error) { panic("index out of range") })
	upload(t, s, "x.pdf", "%PDF", Item{}) // one bad score mustn't stop the queue
	s.Step()
	if r := only(t, s); r.State != "failed" || !strings.Contains(*r.Error, "index out of range") {
		t.Fatalf("got %+v", r)
	}
}

func TestAHandoffIsReadyAtOnceAndAReperformReplacesIt(t *testing.T) {
	s, root := store(t, nil)
	changed := 0
	s.OnChange = func() { changed++ }
	s.MidiDuration = func(midi []byte) (float64, error) {
		if strings.Contains(string(midi), "broken") {
			return 0, errors.New("that MIDI has no notes")
		}
		return float64(len(midi)) / 10, nil
	}
	meta := Handoff{Title: "Ständchen", Composer: "Franz Schubert", Detail: "D 957",
		Source: HandoffSource{Kind: "saxy", Ref: "saxy-42", URL: "https://saxy/42", Licence: "PD"}, Performance: map[string]any{"style": "swing"}}
	a, err := s.AddReady(meta, []byte("MThd 1234"), []byte("<score-partwise/>"))
	ok(t, err)
	if a.ID != "score-standchen" || a.State != "ready" || a.Input != "mid" || a.Source != "saxy" || *a.Ref != "saxy-42" ||
		*a.Page != "https://saxy/42" || *a.Licence != "PD" || *a.Duration != 0.9 || a.Done == nil || a.Detail != "D 957" {
		t.Fatalf("handed over as %+v", a)
	}
	if read(t, root, "scores", a.ID+".mid") != "MThd 1234" || read(t, root, "scores", a.ID, "score.musicxml") != "<score-partwise/>" {
		t.Fatal("the files weren't kept as they came")
	}
	b, err := s.AddReady(meta, []byte("MThd 1234 and a longer one"), nil)
	ok(t, err)
	if a.ID != b.ID || len(s.List()) != 1 || *only(t, s).Duration != 2.6 || b.Added != a.Added || changed != 2 {
		t.Fatalf("handed over again as %+v", b)
	}
	if path, err := s.MidiPath(a.ID); err != nil || read(t, path) != "MThd 1234 and a longer one" {
		t.Fatalf("MidiPath: %v", err)
	}
	_, err = s.AddReady(meta, []byte("not midi"), nil)
	says(t, err, "that isn't a MIDI file")
	_, err = s.AddReady(Handoff{Title: "Broken"}, []byte("MThd broken"), nil)
	says(t, err, "no notes")
	if len(s.List()) != 1 || exists(root, "scores", "score-broken.mid") { // a refusal leaves nothing behind
		t.Fatal("a refused handoff left something")
	}
	s.MidiDuration = nil // nothing here can measure a MIDI file: the length isn't known
	c, err := s.AddReady(Handoff{Title: "Blue Bossa"}, []byte("MThd"), nil)
	ok(t, err)
	if *c.Duration != 0 || c.Source != "saxy" || c.Ref != nil || c.Title != "Blue Bossa" || c.Composer != "Unknown Composer" {
		t.Fatalf("a handoff with nothing said: %+v", c)
	}
	d, err := s.AddReady(Handoff{Title: "Blue Bossa"}, []byte("MThd"), nil) // no ref: nothing to replace
	ok(t, err)
	if d.ID != "score-blue-bossa-2" {
		t.Fatalf("a second one was filed as %s", d.ID)
	}
}

func TestRestartRequeuesWhatWasConverting(t *testing.T) {
	s, root := store(t, nil)
	rec := upload(t, s, "a.xml", "<score-partwise/>", Item{})
	if got, found := s.next(); !found || got.State != "converting" {
		t.Fatalf("taken as %+v", got)
	}
	if !strings.Contains(read(t, root, "scores", "index.json"), `"state": "converting"`) {
		t.Fatal("the state wasn't written down")
	}
	again := open(root, nil)
	if r := only(t, again); r.State != "queued" || r.ID != rec.ID {
		t.Fatalf("after a restart: %+v", r)
	}
}

func TestOnlyWhatThePipelineTakesIsFetched(t *testing.T) {
	s, _ := store(t, nil)
	s.Accepts = []string{"xml"}
	_, err := s.AddItem(Item{Title: "t", Formats: map[string]string{"pdf": "https://x/a.pdf"}})
	says(t, err, "download it")
	_, err = s.AddItem(Item{Title: "t", Formats: map[string]string{"xml": "https://x/a.xml"}})
	says(t, err, "can't fetch")
	s.Fetch = func(string) ([]byte, error) { return []byte("x"), nil }
	_, err = s.AddItem(Item{Title: "t", Formats: map[string]string{"xml": "http://x/a.xml"}})
	says(t, err, "only https sources")
	_, err = s.AddUpload("evil.exe", []byte("MZ"), Item{})
	says(t, err, "the pipeline can't read a .exe file (it takes .xml)")
	_, err = s.AddUpload("noextension", []byte("MZ"), Item{})
	says(t, err, "can't read")
	_, err = s.AddUpload("a.xml", nil, Item{})
	says(t, err, "the file is empty")
	s.Fetch = func(string) ([]byte, error) { return nil, errors.New("mutopia is down") }
	_, err = s.AddItem(Item{Title: "t", Formats: map[string]string{"xml": "https://x/a.xml"}})
	says(t, err, "mutopia is down")
	old := MaxInput
	MaxInput = 3
	defer func() { MaxInput = old }()
	s.Fetch = func(string) ([]byte, error) { return []byte("four"), nil }
	_, err = s.AddItem(Item{Title: "t", Formats: map[string]string{"xml": "https://x/a.xml"}})
	says(t, err, "too big for a piano score")
	if len(s.List()) != 0 {
		t.Fatal("something refused was kept")
	}
	if got := New(t.TempDir(), nil).Accepts; !reflect.DeepEqual(got, pipeline.Accepts) {
		t.Fatalf("a store takes %v unless told", got)
	}
}

func TestIdsFoldAccentsAndNeverCollide(t *testing.T) {
	for title, want := range map[string]string{"Ständchen, D.889": "standchen-d-889", "Gymnopédie No. 1": "gymnopedie-no-1",
		"Dvořák: Humoresque": "dvorak-humoresque", "Straße": "strae", "夜曲": "score", "": "score",
		strings.Repeat("ab ", 30): strings.TrimSuffix(strings.Repeat("ab-", 14), "-")[:40]} {
		if got := slug(title); got != want {
			t.Errorf("slug(%q) = %q, want %q", title, got, want)
		}
	}
	s, _ := store(t, nil)
	a := upload(t, s, "a.xml", "x", Item{Title: "Étude"})
	b := upload(t, s, "b.xml", "x", Item{Title: "Etude"})
	c := upload(t, s, "c.xml", "x", Item{Title: "etude!"})
	if a.ID != "score-etude" || b.ID != "score-etude-2" || c.ID != "score-etude-3" {
		t.Fatalf("ids %s %s %s", a.ID, b.ID, c.ID)
	}
	if list := s.List(); list[0].ID != c.ID || list[2].ID != a.ID { // the newest first
		t.Fatalf("listed as %s … %s", list[0].ID, list[2].ID)
	}
}

func TestAReperformedScoreIsFetchedAgainAndStaysPlayableMeanwhile(t *testing.T) {
	versions := [][]float64{{1}, {2}}
	s, _ := store(t, func(string, string, *pipeline.Job, string) (pipeline.Result, error) {
		v := versions[0]
		versions = versions[1:]
		return pipeline.Result{MusicXML: "<score-partwise/>", Perform: perform(v...)}, nil
	})
	sid := upload(t, s, "a.pdf", "%PDF", Item{}).ID
	s.Step()
	if *only(t, s).Duration != 1.0 {
		t.Fatal("the first performance isn't in")
	}
	_, err := s.Refresh("score-nothing", Ask{Style: nil, TempoScale: nil, PianoParts: nil})
	says(t, err, "only a score the piano performed itself can be performed again")
	r, err := s.Refresh(sid, Ask{Style: nil, TempoScale: nil, PianoParts: nil})
	ok(t, err)
	if r.State != "ready" || !r.Refresh {
		t.Fatalf("asked again as %+v", r)
	}
	rec, found := s.next()
	if !found || rec.ID != sid || only(t, s).State != "ready" || only(t, s).Refresh { // still playable while it is performed
		t.Fatalf("taken as %+v", rec)
	}
	// ... and it says it is in hand: with neither "refresh" nor a state that is not ready, whoever
	// waits for it (the page's list, a deploy) would take the old performance for the new one
	if !only(t, s).Again {
		t.Fatal("a score being performed again doesn't say so")
	}
	s.mu.Lock()
	s.items[sid].Refresh = true
	s.mu.Unlock()
	s.Step()
	if *only(t, s).Duration != 2.0 || only(t, s).Again || s.Step() {
		t.Fatal("the second performance isn't in")
	}
}

func TestAScoreBeingPerformedAgainWhenTheServerStoppedIsPerformedAgain(t *testing.T) {
	n := 0
	convert := func(string, string, *pipeline.Job, string) (pipeline.Result, error) {
		n++
		return pipeline.Result{MusicXML: "<score-partwise/>", Perform: perform(float64(n))}, nil
	}
	s, dir := store(t, convert)
	sid := upload(t, s, "a.pdf", "%PDF", Item{}).ID
	s.Step()
	_, err := s.Refresh(sid, Ask{})
	ok(t, err)
	if _, found := s.next(); !found { // taken in hand, and then the server stops
		t.Fatal("not taken")
	}
	again := New(dir, convert)
	if r := only(t, again); r.Again || !r.Refresh || r.State != "ready" {
		t.Fatalf("after a restart it is %+v", r)
	}
	again.Step()
	if r := only(t, again); *r.Duration != 2.0 || r.Again || r.Refresh {
		t.Fatalf("not performed again after the restart: %+v", r)
	}
}

func TestAFailedFetchAgainKeepsThePerformanceItHad(t *testing.T) {
	calls := 0
	changed := 0
	s, root := store(t, func(string, string, *pipeline.Job, string) (pipeline.Result, error) {
		if calls++; calls > 1 {
			return pipeline.Result{}, errors.New("The piano's part could not be timed. " + strings.Repeat("é", 300))
		}
		return pipeline.Result{MusicXML: "<score-partwise/>", Perform: perform(1)}, nil
	})
	s.OnChange = func() { changed++ }
	sid := upload(t, s, "a.pdf", "%PDF", Item{}).ID
	s.Step()
	before := read(t, root, "scores", sid, "perform.json")
	_, err := s.Refresh(sid, Ask{Style: nil, TempoScale: nil, PianoParts: nil})
	ok(t, err)
	s.Step()
	r := only(t, s)
	if r.State != "ready" || !strings.Contains(r.Warning, "couldn't fetch the latest performance: The piano's part could not be timed.") || r.Error != nil {
		t.Fatalf("after the failure: %+v", r)
	}
	if len([]rune(r.Warning)) != len([]rune("couldn't fetch the latest performance: "))+200 { // cut by letters, not through one
		t.Fatalf("the warning is %d letters", len([]rune(r.Warning)))
	}
	if ready := s.Ready(); len(ready) != 1 || ready[0].ID != sid || read(t, root, "scores", sid, "perform.json") != before || changed != 1 {
		t.Fatal("the performance it had was lost")
	}
}

func TestReimportMakesAFreshScoreFromTheStoredFile(t *testing.T) {
	type seen struct{ data, revision string }
	var saw []seen
	s, _ := store(t, func(path, kind string, job *pipeline.Job, workdir string) (pipeline.Result, error) {
		saw = append(saw, seen{read(t, path), job.Revision})
		job.Revision = "s" + string(rune('0'+len(saw)))
		return pipeline.Result{MusicXML: "<score-partwise/>", Perform: perform(1)}, nil
	})
	s.Accepts = []string{"pdf"}
	s.Fetch = func(string) ([]byte, error) { return []byte("%PDF mutopia"), nil }
	old, err := s.AddItem(Item{Source: "mutopia", Ref: "1590", Title: "Nocturne, Op. 9, No. 2", Composer: "F. F. Chopin", Detail: "1833",
		Formats: map[string]string{"pdf": "https://x/a.pdf"}})
	ok(t, err)
	s.Step()
	fresh, err := s.Reimport(old.ID, nil)
	ok(t, err)
	if fresh.ID == old.ID || fresh.Source != "mutopia" || *fresh.Ref != "1590" || fresh.Detail != "1833" || fresh.State != "queued" {
		t.Fatalf("imported again as %+v", fresh)
	}
	s.Step()
	if !reflect.DeepEqual(saw, []seen{{"%PDF mutopia", ""}, {"%PDF mutopia", ""}}) { // a new pipeline score, same file
		t.Fatalf("the pipeline saw %v", saw)
	}
	revs := map[string]string{}
	for _, r := range s.List() {
		revs[r.ID] = r.Revision
	}
	if !reflect.DeepEqual(revs, map[string]string{old.ID: "s1", fresh.ID: "s2"}) {
		t.Fatalf("revisions %v", revs)
	}
	_, err = s.Reimport("score-nothing", nil)
	says(t, err, "no such score") // one that was removed is said to be gone, not to be the wrong kind
	handed, err := s.AddReady(Handoff{Title: "From Saxy"}, []byte("MThd"), nil)
	ok(t, err)
	_, err = s.Reimport(handed.ID, nil)
	says(t, err, "imported again")
}

func TestRemoveTakesTheDownloadedFileToo(t *testing.T) {
	s, root := store(t, returning(1))
	sid := upload(t, s, "a.pdf", "%PDF", Item{}).ID
	s.Step()
	handed, err := s.AddReady(Handoff{Title: "From Saxy"}, []byte("MThd"), nil)
	ok(t, err)
	ok(t, s.Remove(sid))
	ok(t, s.Remove(handed.ID))
	if exists(root, "scores", sid) || exists(root, "scores", handed.ID+".mid") || exists(root, "scores", handed.ID) || len(s.List()) != 0 {
		t.Fatal("something was left")
	}
	says(t, s.Remove(sid), "no such score 'score-a'")
	if len(open(root, nil).List()) != 0 {
		t.Fatal("the removal wasn't written down")
	}
}

func TestAScoreRemovedWhileItConvertedIsForgotten(t *testing.T) {
	var s *Store
	s, root := store(t, func(path, kind string, job *pipeline.Job, workdir string) (pipeline.Result, error) {
		ok(t, s.Remove(filepath.Base(workdir)))
		return pipeline.Result{MusicXML: "<score-partwise/>", Perform: perform(1)}, nil
	})
	upload(t, s, "a.xml", "<score-partwise/>", Item{})
	if !s.Step() || len(s.List()) != 0 || len(open(root, nil).List()) != 0 {
		t.Fatal("it came back")
	}
}

// zeusLike converts as the pipeline does: the reading kept beside the score, the parts found, and
// Zeus's copy with an id on every note.
func zeusLike(asked *[]pipeline.Job) ConvertFunc {
	return func(path, kind string, job *pipeline.Job, workdir string) (pipeline.Result, error) {
		*asked = append(*asked, pipeline.Job{Style: job.Style, TempoScale: job.TempoScale, PianoParts: job.PianoParts})
		if err := os.WriteFile(filepath.Join(workdir, "score.musicxml"), []byte("<score-partwise/>"), 0o644); err != nil {
			return pipeline.Result{}, err
		}
		job.Parts = []pipeline.Part{{ID: "P1", Name: "Voice", Staves: 1}, {ID: "P2", Name: "Piano", Staves: 2}}
		if job.PianoParts == nil {
			job.PianoParts = []string{"P2"}
		}
		return pipeline.Result{MusicXML: marked, Perform: lied()}, nil
	}
}

func TestAPerformedScoreKeepsItsPrintAndItsClock(t *testing.T) {
	s, root := store(t, zeusLike(new([]pipeline.Job)))
	sid := upload(t, s, "lied.musicxml", "<score-partwise/>", Item{Title: "Ständchen", Composer: "Schubert"}).ID
	s.Step()
	r := only(t, s)
	if r.State != "ready" || !r.Sheet || !reflect.DeepEqual(r.Hands, []int{1, 2}) || *r.Tempo != 60 || *r.WrittenTempo != 80 {
		t.Fatalf("performed as %+v", r)
	}
	if *r.Duration != 1.9 { // when the last note is let go
		t.Fatalf("duration %v", *r.Duration)
	}
	sheet, err := s.Sheet(sid)
	ok(t, err)
	if sheet.MusicXML != marked || !reflect.DeepEqual(sheet.PianoParts, []string{"P2"}) { // the one the notes' ids point into
		t.Fatalf("the sheet is %+v", sheet)
	}
	if read(t, root, "scores", sid, "score.musicxml") != "<score-partwise/>" { // the reading, as read
		t.Fatal("the reading was written over")
	}
	// the reply as the page reads it, key for key
	wire, err := json.Marshal(sheet)
	ok(t, err)
	var got map[string]any
	ok(t, json.Unmarshal(wire, &got))
	want := map[string]any{"id": sid, "title": "Ständchen", "composer": "Schubert", "musicxml": marked,
		"parts":       []any{map[string]any{"id": "P1", "name": "Voice", "staves": 1.0}, map[string]any{"id": "P2", "name": "Piano", "staves": 2.0}},
		"piano_parts": []any{"P2"}, "style": "musical", "tempo_scale": 1.0, "reading": nil, "edited": []any{},
		"correctable": true, "performed": *r.Done, "timing": nil, "dynamics": nil, "ours": true, "warnings": []any{},
		"performance": map[string]any{"barsMs": []any{0.0, 1000.0, 2000.0}, "measures": []any{1.0, 2.0}, "hands": []any{1.0, 2.0},
			"notes": []any{[]any{0.0, 500.0, 72.0, 1.0, 0.0, "zn1"}, []any{1000.0, 1900.0, 48.0, 2.0, 1.0, "zn2", []any{"zn3"}}},
			"tempo": 60.0, "writtenTempo": 80.0, "style": "musical", "durationMs": 2000.0}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the sheet on the wire:\n got %v\nwant %v", got, want)
	}
	p, err := s.Perform(sid)
	ok(t, err)
	on := 0
	for _, e := range music.Events(p) {
		if e.Kind == music.On {
			on++
		}
	}
	if on != 2 || !reflect.DeepEqual(p, lied()) { // the stored performance loses nothing the server uses
		t.Fatalf("the performance read back as %+v", p)
	}
	_, err = s.Sheet("score-nothing")
	says(t, err, "no such score 'score-nothing'")
	_, err = s.Perform("../../etc/passwd")
	says(t, err, "no such score")
	_, err = s.MidiPath("score-../x")
	says(t, err, "no such score")
}

func TestAHandoffHasNoPrintToShow(t *testing.T) {
	s, _ := store(t, nil)
	rec, err := s.AddReady(Handoff{Title: "Blue Bossa", Source: HandoffSource{Kind: "saxy", Ref: "saxy:1"}}, []byte("MThd"), nil)
	ok(t, err)
	if p, err := s.Perform(rec.ID); p != nil || err != nil { // only its MIDI file to play
		t.Fatalf("a handoff's performance: %v %v", p, err)
	}
	_, err = s.Sheet(rec.ID)
	says(t, err, "there is no printed score for this one, only its performance")
	_, err = s.Refresh(rec.ID, Ask{Style: nil, TempoScale: nil, PianoParts: nil})
	says(t, err, "performed itself")
}

func str(s string) *string { return &s }

func TestPerformingAgainWithAStyleSpeedOrParts(t *testing.T) {
	var asked []pipeline.Job
	s, _ := store(t, zeusLike(&asked))
	sid := upload(t, s, "lied.musicxml", "<score-partwise/>", Item{}).ID
	s.Step()
	_, err := s.Refresh(sid, Ask{Style: str("jazzy"), TempoScale: nil, PianoParts: nil})
	says(t, err, "style is musical or literal")
	_, err = s.Refresh(sid, Ask{Style: nil, TempoScale: f64(9), PianoParts: nil})
	says(t, err, "tempo_scale is from 0.25 to 4")
	_, err = s.Refresh(sid, Ask{Style: nil, TempoScale: nil, PianoParts: []string{"P9"}})
	says(t, err, "piano_parts must be some of ['P1', 'P2']")
	_, err = s.Refresh(sid, Ask{Style: nil, TempoScale: nil, PianoParts: []string{}})
	says(t, err, "piano_parts must be some of")
	if r := only(t, s); r.Refresh || r.Style != "" { // a refused asking changes nothing
		t.Fatalf("after refusals: %+v", r)
	}
	r, err := s.Refresh(sid, Ask{Style: str("literal"), TempoScale: f64(0.7501), PianoParts: []string{"P1", "P2"}})
	ok(t, err)
	if r.State != "ready" || r.TempoScale != 0.75 { // still playable meanwhile
		t.Fatalf("asked as %+v", r)
	}
	s.Step()
	if got := asked[len(asked)-1]; got.Style != "literal" || got.TempoScale != 0.75 || !reflect.DeepEqual(got.PianoParts, []string{"P1", "P2"}) {
		t.Fatalf("the pipeline was asked %+v", got)
	}
	sheet, err := s.Sheet(sid)
	ok(t, err)
	if sheet.Style != "literal" || sheet.TempoScale != 0.75 {
		t.Fatalf("the sheet says %s at %v", sheet.Style, sheet.TempoScale)
	}
}

func TestAJobForOldSettingsIsNotTheOneWanted(t *testing.T) {
	fail := true
	s, _ := store(t, func(path, kind string, job *pipeline.Job, workdir string) (pipeline.Result, error) {
		if fail {
			job.OmrJob, job.PerformJob = "omr-3", "perform-7" // still running at Zeus when the wait ran out
			return pipeline.Result{}, errors.New("Zeus took too long; try again later")
		}
		if job.PerformJob != "" || job.OmrJob != "omr-3" {
			t.Errorf("continued with %+v", job)
		}
		job.OmrJob = ""
		return pipeline.Result{MusicXML: "<score-partwise/>", Perform: perform(1)}, nil
	})
	sid := upload(t, s, "a.pdf", "%PDF", Item{}).ID
	s.Step()
	if r := only(t, s); r.PerformJob != "perform-7" || r.OmrJob != "omr-3" || r.State != "failed" { // so a retry continues them
		t.Fatalf("after the wait ran out: %+v", r)
	}
	fail = false
	r, err := s.Refresh(sid, Ask{Style: str("literal"), TempoScale: nil, PianoParts: nil})
	ok(t, err)
	if r.State != "queued" || r.PerformJob != "" || r.Error != nil {
		t.Fatalf("asked again as %+v", r)
	}
	s.Step()
	if r := only(t, s); r.State != "ready" || r.OmrJob != "" || r.PerformJob != "" {
		t.Fatalf("in the end: %+v", r)
	}
}

func TestAScoreWaitingForAChoiceOfPartKeepsThePartsFound(t *testing.T) {
	s, _ := store(t, func(path, kind string, job *pipeline.Job, workdir string) (pipeline.Result, error) {
		job.Parts = []pipeline.Part{{ID: "P1", Name: "Violin", Staves: 1}, {ID: "P2", Name: "Cello", Staves: 1}}
		if len(job.PianoParts) == 0 {
			return pipeline.Result{}, &pipeline.Error{Message: "which part should the piano play? This score has Violin, Cello"}
		}
		return pipeline.Result{MusicXML: "<score-partwise/>", Perform: lied()}, nil
	})
	sid := upload(t, s, "duo.musicxml", "<score-partwise/>", Item{}).ID
	s.Step()
	r := only(t, s)
	if r.State != "failed" || len(r.Parts) != 2 || r.Parts[0].Name != "Violin" || r.Parts[1].Name != "Cello" {
		t.Fatalf("waiting as %+v", r)
	}
	_, err := s.Refresh(sid, Ask{Style: nil, TempoScale: nil, PianoParts: []string{"P2"}})
	ok(t, err)
	s.Step()
	if only(t, s).State != "ready" {
		t.Fatal("the choice wasn't used")
	}
}

func TestARecordIsWrittenWithTheKeysThePageReads(t *testing.T) {
	// The wire contract: a key renamed here is a page that silently shows nothing.
	var asked []pipeline.Job
	s, root := store(t, zeusLike(&asked))
	sid := upload(t, s, "lied.musicxml", "<score-partwise/>", Item{Title: "Lied"}).ID
	keys := func() map[string]any {
		var index map[string]map[string]any
		ok(t, json.Unmarshal([]byte(read(t, root, "scores", "index.json")), &index))
		return index[sid]
	}
	fresh := keys()
	for _, k := range []string{"id", "title", "composer", "detail", "source", "ref", "page", "licence", "input", "state", "error", "added", "done", "duration"} {
		if _, there := fresh[k]; !there {
			t.Errorf("a new record has no %q", k)
		}
	}
	// (fourteen always, and "unnamed": this one was brought with a title and no composer)
	if len(fresh) != 15 || len(fresh["unnamed"].([]any)) != 1 || fresh["ref"] != nil || fresh["error"] != nil || fresh["duration"] != nil || fresh["composer"] != "Unknown Composer" ||
		fresh["title"] != "Lied" || fresh["source"] != "upload" || fresh["detail"] != "" || fresh["input"] != "musicxml" {
		t.Fatalf("a new record is %v", fresh)
	}
	s.Step()
	_, err := s.Refresh(sid, Ask{Style: str("literal"), TempoScale: f64(0.5), PianoParts: nil})
	ok(t, err)
	done := keys()
	for k, want := range map[string]any{"state": "ready", "sheet": true, "hands": []any{1.0, 2.0}, "tempo": 60.0, "written_tempo": 80.0,
		"parts":       []any{map[string]any{"id": "P1", "name": "Voice", "staves": 1.0}, map[string]any{"id": "P2", "name": "Piano", "staves": 2.0}},
		"piano_parts": []any{"P2"}, "style": "literal", "tempo_scale": 0.5, "refresh": true, "duration": 1.9} {
		if !reflect.DeepEqual(done[k], want) {
			t.Errorf("%s is %v, want %v", k, done[k], want)
		}
	}
	job, _ := json.Marshal(Record{Job: pipeline.Job{OmrJob: "o", PerformJob: "p", Warning: "w", Warnings: []string{"x"}, PerformedAs: "literal",
		Revision: "r", Reading: &pipeline.Reading{Measures: 40, Low: 1, Pages: 2}}, Edited: [][2]string{{"P1", "3"}}, Performance: "kept"})
	for _, k := range []string{`"omr_job":"o"`, `"perform_job":"p"`, `"warning":"w"`, `"warnings":["x"]`, `"performed_as":"literal"`, `"revision":"r"`,
		`"reading":{"measures":40,"low":1,"pages":2}`, `"edited":[["P1","3"]]`, `"performance":"kept"`} {
		if !strings.Contains(string(job), k) {
			t.Errorf("a record doesn't write %s: %s", k, job)
		}
	}
}

func TestAnIndexPianodWroteIsRead(t *testing.T) {
	root := t.TempDir()
	ok(t, os.MkdirAll(filepath.Join(root, "scores"), 0o755))
	ok(t, os.WriteFile(filepath.Join(root, "scores", "index.json"), []byte(`{
 "score-gymnopedie-no-1": {"added": 1795000000.5, "composer": "Erik Satie", "detail": "", "done": 1795000100.25, "duration": 187.3,
  "edited": [["P1", "12"]], "error": null, "hands": [1, 2], "id": "score-gymnopedie-no-1", "input": "pdf", "licence": null,
  "omr_job": null, "page": "https://imslp.org/x", "parts": [{"id": "P1", "name": "Piano", "staves": 2}], "perform_job": null,
  "performed_as": "musical", "piano_parts": ["P1"], "reading": {"low": 3, "measures": 78, "pages": 3}, "ref": null, "refresh": false,
  "revision": "0123456789ab", "sheet": true, "source": "upload", "state": "ready", "style": "literal", "tempo": 66.0, "tempo_scale": 0.9,
  "title": "Gymnopédie No. 1", "warning": "doubtful reading: some bars may be wrong", "warnings": [], "written_tempo": 72.0},
 "score-blue-bossa": {"added": 1794000000.0, "composer": "Kenny Dorham", "detail": "", "done": 1794000000.0, "duration": 95.0, "error": null,
  "id": "score-blue-bossa", "input": "mid", "licence": null, "page": null, "performance": {"style": "bossa"}, "ref": "saxy:1",
  "source": "saxy", "state": "ready", "title": "Blue Bossa"}}`), 0o644))
	s := open(root, nil)
	list := s.List()
	if len(list) != 2 || list[0].ID != "score-gymnopedie-no-1" {
		t.Fatalf("read as %+v", list)
	}
	g := list[0]
	if g.Added != 1795000000.5 || *g.Duration != 187.3 || !reflect.DeepEqual(g.Edited, [][2]string{{"P1", "12"}}) || *g.Page != "https://imslp.org/x" ||
		g.Style != "literal" || g.TempoScale != 0.9 || g.Parts[0].Staves != 2 || !g.Sheet || *g.Tempo != 66 || g.Warning == "" || g.Revision != "0123456789ab" {
		t.Fatalf("read as %+v", g)
	}
	if b := list[1]; *b.Ref != "saxy:1" || !reflect.DeepEqual(b.Performance, map[string]any{"style": "bossa"}) {
		t.Fatalf("read as %+v", b)
	}

	ok(t, os.WriteFile(filepath.Join(root, "scores", "index.json"), []byte(`{"score-x": {"id": `), 0o644))
	if len(open(root, nil).List()) != 0 || !exists(root, "scores", "index.json.corrupt") { // kept for the post-mortem
		t.Fatal("a corrupt index wasn't set aside")
	}
}

func TestOnlyAStoredPageOfARealScoreHasAPath(t *testing.T) {
	s, root := store(t, returning(1))
	sid := upload(t, s, "a.pdf", "%PDF", Item{}).ID
	ok(t, os.MkdirAll(filepath.Join(root, "scores", sid, "pages"), 0o755))
	ok(t, os.WriteFile(filepath.Join(root, "scores", sid, "pages", "2.png"), []byte("\x89PNG"), 0o644))
	if path, found := s.PagePath(sid, 2); !found || path != filepath.Join(root, "scores", sid, "pages", "2.png") {
		t.Fatalf("page 2 is at %q", path)
	}
	for _, c := range []struct {
		id string
		n  int
	}{{sid, 1}, {sid, 0}, {sid, -2}, {"score-nothing", 2}, {"../" + sid, 2}, {sid + "/../" + sid, 2}, {"", 2}} {
		if path, found := s.PagePath(c.id, c.n); found {
			t.Errorf("page %d of %q is at %q", c.n, c.id, path)
		}
	}
}

func TestTheQueueRunsUntilItIsToldToStop(t *testing.T) {
	var converted atomic.Int32
	s, _ := store(t, func(string, string, *pipeline.Job, string) (pipeline.Result, error) {
		converted.Add(1)
		return pipeline.Result{MusicXML: "<score-partwise/>", Perform: perform(1)}, nil
	})
	upload(t, s, "a.xml", "<score-partwise/>", Item{})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { s.Run(ctx); close(stopped) }()
	wait := func(n int32) {
		t.Helper()
		for began := time.Now(); converted.Load() < n || len(s.Ready()) < int(n); time.Sleep(2 * time.Millisecond) {
			if time.Since(began) > 5*time.Second {
				t.Fatalf("score %d was never converted", n)
			}
		}
	}
	wait(1)
	upload(t, s, "b.xml", "<score-partwise/>", Item{}) // an import wakes the queue: nobody waits a minute
	wait(2)
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Run didn't stop")
	}
}

// --- correcting a bar (the grammar and the rewriting are Saxy's barpencil; a stand-in here) ---

const tiny = `<score-partwise><part id="P1"><measure number="1">C4/w|C3/w</measure>` +
	`<measure number="2">E4/w voice2|C3/w</measure><measure number="3">triplet|r/w</measure></part></score-partwise>`

// read is a store with one score read from a PDF, as the pipeline leaves it; sent is the score as
// it was each time it went to be performed.
func readScore(t *testing.T) (s *Store, root, sid string, sent *[]string) {
	t.Helper()
	sent = new([]string)
	s, root = store(t, func(path, kind string, job *pipeline.Job, workdir string) (pipeline.Result, error) {
		kept := filepath.Join(workdir, "score.musicxml")
		if !exists(kept) { // as the pipeline: a kept reading isn't read again
			ok(t, os.WriteFile(kept, []byte(tiny), 0o644))
			ok(t, os.WriteFile(filepath.Join(workdir, "reading.json"), []byte(`{"job": "omr-1", "pages": 1, "kept": [1], "measures": [
			 {"part": "P1", "number": 1, "page": 1, "bbox": [10, 20, 300, 80], "confidence": 0.4, "flags": ["the beats don't add up"]},
			 {"part": "P1", "number": "2", "page": 1, "bbox": [310, 20, 300, 80], "confidence": 0.97, "flags": []},
			 {"part": "P1", "number": 3, "page": 1, "bbox": null, "confidence": null, "flags": null}]}`), 0o644))
		}
		job.Parts = []pipeline.Part{{ID: "P1", Name: "Piano", Staves: 2}}
		job.PianoParts = []string{"P1"}
		*sent = append(*sent, read(t, kept))
		return pipeline.Result{MusicXML: marked, Perform: lied()}, nil
	})
	sid = upload(t, s, "piece.pdf", "%PDF-1.4", Item{Title: "Piece"}).ID
	s.Step()
	return s, root, sid, sent
}

func refusal(t *testing.T, err error, code, words string) {
	t.Helper()
	var no *bars.Error
	if !errors.As(err, &no) || no.Code != code || !strings.Contains(no.Message, words) {
		t.Fatalf("wanted a %s refusal saying %q, got %#v", code, words, err)
	}
}

func TestThePageOffersCorrectingOnlyWhereItCanBeDone(t *testing.T) {
	s, _, sid, _ := readScore(t)
	sheet, err := s.Sheet(sid)
	ok(t, err)
	want := &Doubts{Pages: 1, Kept: []int{1}, Doubtful: [][2]string{{"P1", "1"}, {"P1", "3"}}}
	if !sheet.Correctable || !reflect.DeepEqual(sheet.Reading, want) {
		t.Fatalf("the sheet says %+v", sheet.Reading)
	}
	bars.Bin = []string{"/nonexistent/barpencil"}
	defer func() { bars.Bin = fakeBarpencil }()
	if sheet, err = s.Sheet(sid); err != nil || sheet.Correctable {
		t.Fatal("correcting is offered with no bar editor")
	}
	_, err = s.Bar(sid, "P1", "1")
	var fault *bars.Fault
	if !errors.As(err, &fault) {
		t.Fatalf("no bar editor is a fault, got %v", err)
	}
}

func TestABarComesWithWhereItIsOnThePageAndWhyItWasDoubted(t *testing.T) {
	s, _, sid, _ := readScore(t)
	bar, err := s.Bar(sid, "P1", "1")
	ok(t, err)
	wire, err := json.Marshal(bar)
	ok(t, err)
	var got map[string]any
	ok(t, json.Unmarshal(wire, &got))
	want := map[string]any{"part": "P1", "number": "1", "meter": "4/4", "staves": []any{"C4/w", "C3/w"},
		"musicxml": "<score-partwise><one-bar>C4/w|C3/w</one-bar></score-partwise>",
		"print": map[string]any{"page": 1.0, "bbox": []any{10.0, 20.0, 300.0, 80.0}, "confidence": 0.4, "doubtful": true,
			"flags": []any{"the beats don't add up"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the bar on the wire:\n got %v\nwant %v", got, want)
	}
	two, err := s.Bar(sid, "P1", "2") // the reading may number a bar as text or as a number
	ok(t, err)
	if p := two["print"].(*Print); p == nil || p.Doubtful || p.Confidence != 0.97 || len(p.Flags) != 0 {
		t.Fatalf("bar 2 is printed %+v", p)
	}
	if lost := two["loses"].([]any)[0]; !reflect.DeepEqual(lost, map[string]any{"what": "voice", "staff": 1.0, "count": 1.0}) {
		t.Fatalf("bar 2 loses %v", lost)
	}
	_, err = s.Bar(sid, "P1", "9")
	refusal(t, err, "bad_ref", "no bar 9")
	_, err = s.Bar("score-nothing", "P1", "1")
	says(t, err, "no such score 'score-nothing'")

	ok(t, os.Remove(filepath.Join(s.dir, sid, "reading.json"))) // a bar nothing is known of on the page
	bar, err = s.Bar(sid, "P1", "1")
	ok(t, err)
	if wire, _ := json.Marshal(bar["print"]); string(wire) != "null" {
		t.Fatalf("print is %s", wire)
	}
}

func TestARetypedBarIsWrittenAndTheScorePerformedAgain(t *testing.T) {
	s, root, sid, sent := readScore(t)
	folder := filepath.Join(root, "scores", sid)
	seen, err := s.BarPreview(sid, "P1", "1", []string{"D4/w", "C3/w"})
	ok(t, err)
	if !reflect.DeepEqual(seen["staves"], []any{"D4/w", "C3/w"}) || !strings.Contains(read(t, folder, "score.musicxml"), "C4/w|C3/w") { // a preview writes nothing
		t.Fatalf("previewed as %v", seen)
	}
	r, err := s.BarWrite(sid, "P1", "1", []string{"D4/w", "C3/w"})
	ok(t, err)
	if !reflect.DeepEqual(r.Bar.(map[string]any)["staves"], []any{"D4/w", "C3/w"}) || !reflect.DeepEqual(r.Score.Edited, [][2]string{{"P1", "1"}}) {
		t.Fatalf("written as %+v", r)
	}
	if r.Score.State != "ready" || !r.Score.Refresh { // playable meanwhile
		t.Fatalf("the score is %+v", r.Score)
	}
	if wire, _ := json.Marshal(r); !strings.HasPrefix(string(wire), `{"bar":{`) || !strings.Contains(string(wire), `"score":{"id":"`+sid+`"`) {
		t.Fatalf("the reply on the wire: %s", wire)
	}
	if !strings.Contains(read(t, folder, "score.musicxml"), `<measure number="1">D4/w|C3/w</measure>`) || read(t, folder, "score.asread.musicxml") != tiny {
		t.Fatal("the bar wasn't written, or what Zeus read wasn't kept")
	}
	s.Step()
	if rec := only(t, s); !strings.Contains((*sent)[len(*sent)-1], "D4/w|C3/w") || rec.Refresh { // Zeus performed the edit
		t.Fatalf("performed again as %+v", rec)
	}
	bar, err := s.Bar(sid, "P1", "1")
	ok(t, err)
	if p := bar["print"].(*Print); p.Doubtful || p.Confidence != 1 || len(p.Flags) != 0 { // someone has seen to it
		t.Fatalf("a corrected bar is still doubted: %+v", p)
	}
	_, err = s.BarWrite(sid, "P1", "1", []string{"E4/w", "C3/w"})
	ok(t, err)
	if rec := only(t, s); !reflect.DeepEqual(rec.Edited, [][2]string{{"P1", "1"}}) || read(t, folder, "score.asread.musicxml") != tiny { // once in the list
		t.Fatalf("edited twice: %+v", rec.Edited)
	}
	sheet, err := s.Sheet(sid)
	ok(t, err)
	if !reflect.DeepEqual(sheet.Edited, [][2]string{{"P1", "1"}}) {
		t.Fatalf("the sheet says edited %v", sheet.Edited)
	}
}

func TestWhatCannotBeWrittenIsRefusedAndNothingChanges(t *testing.T) {
	s, root, sid, _ := readScore(t)
	folder := filepath.Join(root, "scores", sid)
	before := read(t, folder, "score.musicxml")
	_, err := s.BarWrite(sid, "P1", "1", []string{"D4", "C3/w"})
	refusal(t, err, "bad_bar", "adds up to 2 beats")
	_, err = s.BarWrite(sid, "P1", "2", []string{"E4/w", "C3/w"}) // it would delete the second voice
	says(t, err, "this bar has more than one voice on a staff; retyping it here would delete the others")
	_, err = s.Bar(sid, "P1", "3")
	refusal(t, err, "bar_unwritable", "")
	_, err = s.BarWrite(sid, "P1", "1", nil)
	says(t, err, "staves is a list with one line of text for each staff of the bar")
	_, err = s.BarPreview(sid, "P1", "1", []string{})
	says(t, err, "staves is a list")
	if read(t, folder, "score.musicxml") != before || exists(folder, "score.asread.musicxml") || only(t, s).Refresh || only(t, s).Edited != nil {
		t.Fatal("a refusal changed something")
	}
}

func TestOnlyAScoreThePianoPerformedItselfHasBarsToCorrect(t *testing.T) {
	s, _ := store(t, nil)
	rec, err := s.AddReady(Handoff{Title: "From Saxy", Source: HandoffSource{Kind: "saxy", Ref: "x"}}, []byte("MThd"), []byte(tiny))
	ok(t, err)
	_, err = s.Bar(rec.ID, "P1", "1")
	says(t, err, "only a score the piano performed itself can be corrected")
	_, err = s.BarWrite(rec.ID, "P1", "1", []string{"D4/w", "C3/w"})
	says(t, err, "performed itself")
	if sheet, err := s.Sheet(rec.ID); err != nil || sheet.Correctable || sheet.Performance != nil || sheet.MusicXML != tiny {
		t.Fatalf("a handoff's sheet: %+v %v", sheet, err)
	}
	queued, _ := store(t, nil)
	waiting := upload(t, queued, "a.pdf", "%PDF", Item{})
	_, err = queued.Bar(waiting.ID, "P1", "1") // not performed yet
	says(t, err, "performed itself")
}

func TestWhatThePageHoldsIsKeptAndCanBeSaidAgainOnAReimport(t *testing.T) {
	var asked []string
	s := New(t.TempDir(), func(path, kind string, job *pipeline.Job, workdir string) (pipeline.Result, error) {
		asked = append(asked, job.Layout)
		return pipeline.Result{MusicXML: "<score-partwise/>", Perform: lied()}, nil
	})
	rec, err := s.AddUpload("concerto.pdf", []byte("%PDF-1.4"), Item{Layout: "solo-with-piano"})
	if err != nil || rec.Layout != "solo-with-piano" {
		t.Fatalf("%+v %v", rec, err)
	}
	s.Step()
	again, err := s.Reimport(rec.ID, nil) // the same page, described the same way
	if err != nil || again.Layout != "solo-with-piano" {
		t.Fatalf("%+v %v", again, err)
	}
	piano := "piano"
	other, err := s.Reimport(rec.ID, &piano) // or described afresh
	if err != nil || other.Layout != "piano" {
		t.Fatalf("%+v %v", other, err)
	}
	s.Step()
	s.Step()
	if len(asked) != 3 || asked[0] != "solo-with-piano" || asked[1] != "solo-with-piano" || asked[2] != "piano" {
		t.Fatalf("the pipeline was told %v", asked)
	}
	if _, err := s.AddUpload("x.pdf", []byte("%PDF-1.4"), Item{Layout: "orchestra"}); err == nil || !strings.Contains(err.Error(), "piano or solo-with-piano") {
		t.Fatalf("an unknown layout: %v", err)
	}
	if len(s.List()) != 3 {
		t.Fatalf("a refused upload left something behind: %d scores", len(s.List()))
	}
}

func TestAScoreNobodyNamedTakesItsNameFromItsOwnPage(t *testing.T) {
	read := pipeline.Reading{Pages: 5, Title: "Violin Concerto in B minor Op. 35 No. 2", Composer: "O. Rieding (1840-1918)"}
	s := New(t.TempDir(), func(path, kind string, job *pipeline.Job, workdir string) (pipeline.Result, error) {
		r := read
		job.Reading = &r
		return pipeline.Result{MusicXML: "<score-partwise/>", Perform: lied()}, nil
	})
	blank, err := s.AddUpload("op35.pdf", []byte("%PDF-1.4"), Item{})
	ok(t, err)
	if blank.Title != "op35" || len(blank.Unnamed) != 2 {
		t.Fatalf("until it is read it goes by its file's name: %+v", blank)
	}
	named, err := s.AddUpload("scan.pdf", []byte("%PDF-1.4"), Item{Title: "My own title", Composer: "Rieding, Oskar"})
	ok(t, err)
	half, err := s.AddUpload("x.pdf", []byte("%PDF-1.4"), Item{Composer: "Somebody"})
	ok(t, err)
	for s.Step() {
	}
	got, _ := s.Get(blank.ID)
	if got.Title != "Violin Concerto in B minor Op. 35 No. 2" || got.Composer != "O. Rieding" || len(got.Unnamed) != 0 {
		t.Fatalf("named from the page: %q by %q (%v)", got.Title, got.Composer, got.Unnamed)
	}
	if got, _ := s.Get(named.ID); got.Title != "My own title" || got.Composer != "Rieding, Oskar" {
		t.Fatalf("what a person typed was replaced: %+v", got)
	}
	if got, _ := s.Get(half.ID); got.Title != read.Title || got.Composer != "Somebody" {
		t.Fatalf("only what was not given is taken from the page: %+v", got)
	}
	read = pipeline.Reading{Pages: 1} // a page that says nothing above the music
	silent, err := s.AddUpload("mystery.pdf", []byte("%PDF-1.4"), Item{})
	ok(t, err)
	s.Step()
	if got, _ := s.Get(silent.ID); got.Title != "mystery" || len(got.Unnamed) != 2 {
		t.Fatalf("with nothing printed it keeps the file's name: %+v", got)
	}
}

func TestHowFarAPerformanceBendsCanBeAsked(t *testing.T) {
	var asked [][2]*float64
	s := New(t.TempDir(), func(path, kind string, job *pipeline.Job, workdir string) (pipeline.Result, error) {
		asked = append(asked, [2]*float64{job.Timing, job.Dynamics})
		return pipeline.Result{MusicXML: "<score-partwise/>", Perform: lied()}, nil
	})
	rec, err := s.AddUpload("lied.musicxml", []byte("<score-partwise/>"), Item{Title: "Lied"})
	ok(t, err)
	s.Step()
	if asked[0][0] != nil || asked[0][1] != nil {
		t.Fatal("nothing asked, nothing sent: the norm for the music is Zeus's to choose")
	}
	got, err := s.Refresh(rec.ID, Ask{Timing: f64(0), Dynamics: f64(2.004)})
	ok(t, err)
	if got.Timing == nil || *got.Timing != 0 || *got.Dynamics != 2 {
		t.Fatalf("kept on the record: %v %v", got.Timing, got.Dynamics)
	}
	s.Step()
	if *asked[1][0] != 0 || *asked[1][1] != 2 {
		t.Fatalf("sent to the pipeline: %v %v", *asked[1][0], *asked[1][1])
	}
	_, err = s.Refresh(rec.ID, Ask{Dynamics: f64(1.5)}) // one alone leaves the other as it was
	ok(t, err)
	s.Step()
	if *asked[2][0] != 0 || *asked[2][1] != 1.5 {
		t.Fatalf("the other dial was lost: %v %v", *asked[2][0], *asked[2][1])
	}
	for _, bad := range []Ask{{Timing: f64(3.5)}, {Dynamics: f64(-1)}} {
		if _, err := s.Refresh(rec.ID, bad); err == nil || !strings.Contains(err.Error(), "from 0 to 3") {
			t.Fatalf("out of range was accepted: %v", err)
		}
	}
}

func TestAScoreCanBeAskedForWithItsDialsAlreadySet(t *testing.T) {
	var asked [][2]*float64
	s := New(t.TempDir(), func(path, kind string, job *pipeline.Job, workdir string) (pipeline.Result, error) {
		asked = append(asked, [2]*float64{job.Timing, job.Dynamics})
		return pipeline.Result{MusicXML: "<score-partwise/>", Perform: lied()}, nil
	})
	rec, err := s.AddUpload("lied.musicxml", []byte("<score-partwise/>"), Item{Title: "Lied", Timing: f64(0.5), Dynamics: f64(2)})
	ok(t, err)
	if *rec.Timing != 0.5 || *rec.Dynamics != 2 {
		t.Fatalf("kept from the start: %v %v", rec.Timing, rec.Dynamics)
	}
	s.Step()
	if *asked[0][0] != 0.5 || *asked[0][1] != 2 {
		t.Fatal("the first performance was not asked for that way")
	}
	if _, err := s.AddUpload("x.musicxml", []byte("<score-partwise/>"), Item{Timing: f64(4)}); err == nil || !strings.Contains(err.Error(), "from 0 to 3") {
		t.Fatalf("out of range: %v", err)
	}
	if len(s.List()) != 1 {
		t.Fatal("a refused one left something behind")
	}
}
