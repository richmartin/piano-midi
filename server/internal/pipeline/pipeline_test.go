package pipeline

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"piano/internal/zeus"
)

type part struct {
	id, name string
	staves   int
}

// musicxml makes a MusicXML with those parts, one bar each.
func musicxml(parts ...part) string {
	var plist, body strings.Builder
	for _, p := range parts {
		fmt.Fprintf(&plist, `<score-part id="%s"><part-name>%s</part-name></score-part>`, p.id, p.name)
		staves := ""
		if p.staves > 1 {
			staves = fmt.Sprintf("<staves>%d</staves>", p.staves)
		}
		fmt.Fprintf(&body, `<part id="%s"><measure number="1"><attributes><divisions>1</divisions>%s</attributes>`+
			`<note><pitch><step>C</step><octave>4</octave></pitch><duration>4</duration><staff>1</staff></note></measure></part>`,
			p.id, staves)
	}
	return "<?xml version=\"1.0\"?>\n<score-partwise version=\"4.0\">\n  <part-list>" + plist.String() +
		"</part-list>\n  " + body.String() + "\n</score-partwise>"
}

func performance() map[string]any {
	var p map[string]any
	must(json.Unmarshal([]byte(`{
	 "notes": [{"startMs": 0.0, "endMs": 500.0, "pitch": 60, "velocity": 70, "part": "P1", "measure": 1, "noteId": "a", "staff": 1},
	           {"startMs": 0.0, "endMs": 1000.0, "pitch": 36, "velocity": 50, "part": "P1", "measure": 1, "noteId": "b", "staff": 2}],
	 "pedals": [{"atMs": 10.0, "cc": 64, "value": 127}, {"atMs": 900.0, "cc": 64, "value": 0}],
	 "barsMs": [0, 2000.0], "measureMap": [{"index": 0, "measure": 1}],
	 "tempoBpm": 120.0, "writtenTempoBpm": 120.0, "durationMs": 2000.0, "style": "musical",
	 "warnings": [], "model": "perform-musical-rules-1", "revision": "0123456789ab"}`), &p))
	return p
}

func with(p map[string]any, more map[string]any) map[string]any {
	out := maps.Clone(p)
	maps.Copy(out, more)
	return out
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

type call struct {
	method, path string
	body         []byte
	ctype, prio  string
}

// fakeZeus is Zeus's omr and perform as its handlers answer (jobs.go, orpheus/server.py), scripted
// per test. It is a real HTTP server, so the client's reading of 404s and 5xxs is under test too.
type fakeZeus struct {
	mu        sync.Mutex
	xml       string
	perform   map[string]any
	states    map[string][]string
	quality   map[string]any
	gone      map[string]bool
	calls     []call
	down      int     // calls that fail as an outage before Zeus is back
	pagesGone bool    // the reading's page images have been swept
	marked    *string // the id-bearing score artefact, when Zeus has one
	client    *zeus.Client
}

func newZeus(t *testing.T) *fakeZeus {
	t.Helper()
	z := &fakeZeus{xml: musicxml(part{"P1", "Piano", 2}), perform: performance(),
		states:  map[string][]string{"omr": {"running", "done"}, "perform": {"done"}},
		quality: map[string]any{"measures": 40, "low": 1}, gone: map[string]bool{}}
	srv := httptest.NewServer(z)
	t.Cleanup(srv.Close)
	z.client = &zeus.Client{URL: srv.URL, Token: "t"}
	return z
}

func (z *fakeZeus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	z.mu.Lock()
	defer z.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	path := r.URL.Path
	z.calls = append(z.calls, call{r.Method, path, body, r.Header.Get("Content-Type"), r.Header.Get("X-Zeus-Priority")})
	reply := func(status int, v any) {
		w.WriteHeader(status)
		must(json.NewEncoder(w).Encode(v))
	}
	jobGone := func() { reply(404, map[string]any{"error": "no such job", "code": "job_not_found"}) }
	if r.Header.Get("Authorization") != "Bearer t" {
		reply(401, map[string]any{"error": "who are you?"})
		return
	}
	if z.down > 0 {
		z.down--
		reply(503, map[string]any{"error": "restarting"})
		return
	}
	cap := strings.Split(path, "/")[3]
	job := path[strings.LastIndex(path, "/")+1:]
	switch {
	case strings.HasSuffix(path, ".png"):
		if z.pagesGone {
			jobGone()
			return
		}
		w.Write([]byte("\x89PNG page " + path[strings.LastIndex(path, "-")+1:]))
	case strings.HasSuffix(path, "/score.musicxml"):
		if z.marked == nil {
			jobGone()
			return
		}
		io.WriteString(w, *z.marked)
	case r.Method == "POST":
		reply(202, map[string]any{"job": fmt.Sprintf("%s-%d", cap, len(z.postsLocked(cap)))})
	case z.gone[job]:
		jobGone()
	default:
		state := z.states[cap][0]
		if len(z.states[cap]) > 1 {
			z.states[cap] = z.states[cap][1:]
		}
		out := map[string]any{"job": job, "state": state}
		if state == "failed" {
			out["error"] = "no staves found on any page"
		}
		if state == "done" && cap == "perform" {
			out["result"] = z.perform
		} else if state == "done" {
			out["result"] = map[string]any{
				"musicxml": z.xml, "parts": []any{}, "quality": z.quality, "pages": 2, "pageDpi": 300,
				"pageImages": []string{"/ai/v1/omr/jobs/" + job + "/page-1.png", "/ai/v1/omr/jobs/" + job + "/page-2.png"},
				"measures": []any{map[string]any{"part": "P1", "number": 1, "page": 1, "bbox": []int{10, 20, 300, 80},
					"confidence": 0.4, "flags": []string{"no voice reaches the bar line"}, "implicit": false, "printedNumber": "1"}},
				"realised": []any{}, "warnings": []string{"read twice"}}
		}
		reply(200, out)
	}
}

func (z *fakeZeus) postsLocked(cap string) []call {
	var out []call
	for _, c := range z.calls {
		if c.method == "POST" && c.path == "/ai/v1/"+cap {
			out = append(out, c)
		}
	}
	return out
}

func (z *fakeZeus) posts(cap string) []call {
	z.mu.Lock()
	defer z.mu.Unlock()
	return z.postsLocked(cap)
}

func (z *fakeZeus) sent(t *testing.T, c call) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(c.body, &body); err != nil {
		t.Fatalf("what was sent isn't JSON: %v", err)
	}
	return body
}

// convert writes data as name in the test's folder and converts it, as the store would.
func convert(t *testing.T, z *fakeZeus, dir, name string, data []byte, job *Job) (Result, *Job, string, error) {
	t.Helper()
	if job == nil {
		job = &Job{}
	}
	path := filepath.Join(dir, name)
	must(os.WriteFile(path, data, 0o644))
	work := filepath.Join(dir, "work")
	must(os.MkdirAll(work, 0o755))
	p := New(z.client)
	p.Sleep = func(time.Duration) {}
	out, err := p.Convert(path, name[strings.LastIndex(name, ".")+1:], job, work)
	return out, job, work, err
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func refused(t *testing.T, err error, why string) {
	t.Helper()
	var pe *Error
	if !errors.As(err, &pe) || !strings.Contains(err.Error(), why) {
		t.Fatalf("wanted a pipeline error about %q, got %v", why, err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	ok(t, err)
	return string(b)
}

func TestAPDFIsReadByZeusThenPerformed(t *testing.T) {
	z := newZeus(t)
	out, job, work, err := convert(t, z, t.TempDir(), "input.pdf", []byte("%PDF-1.4 scan"), &Job{Layout: "piano"})
	ok(t, err)
	omr, perform := z.posts("omr")[0], z.posts("perform")[0]
	if !bytes.Contains(omr.body, []byte("%PDF-1.4 scan")) || !bytes.Contains(omr.body, []byte(`name="hint"`)) ||
		!bytes.Contains(omr.body, []byte("pianoform")) || !bytes.Contains(omr.body, []byte(`name="file"; filename="score.pdf"`)) {
		t.Fatalf("the reading was asked for with %q", omr.body)
	}
	if !strings.HasPrefix(omr.ctype, "multipart/form-data") || omr.prio != "deferred" || perform.prio != "deferred" {
		t.Fatalf("omr sent as %q at priority %q", omr.ctype, omr.prio)
	}
	// nothing Zeus would refuse: it takes these fields and no others
	want := map[string]any{"musicxml": z.xml, "parts": []any{"P1"}, "style": "musical", "seed": 7.0}
	if got := z.sent(t, perform); !reflect.DeepEqual(got, want) {
		t.Fatalf("perform was sent %v", got)
	}
	if out.Perform.Style != "musical" || out.MusicXML != z.xml {
		t.Fatalf("got %+v", out)
	}
	if read(t, filepath.Join(work, "score.musicxml")) != z.xml { // kept: a retry doesn't read it again
		t.Fatal("the reading wasn't kept")
	}
	if !reflect.DeepEqual(job.Parts, []Part{{ID: "P1", Name: "Piano", Staves: 2}}) || !reflect.DeepEqual(job.PianoParts, []string{"P1"}) {
		t.Fatalf("parts %v, playing %v", job.Parts, job.PianoParts)
	}
}

func TestMusicXMLSkipsTheReading(t *testing.T) {
	z := newZeus(t)
	_, _, _, err := convert(t, z, t.TempDir(), "input.musicxml", []byte(z.xml), nil)
	ok(t, err)
	if len(z.posts("omr")) != 0 || len(z.posts("perform")) != 1 {
		t.Fatalf("omr %d, perform %d", len(z.posts("omr")), len(z.posts("perform")))
	}
}

func mxl(t *testing.T, files ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for i := 0; i < len(files); i += 2 {
		f, err := w.Create(files[i])
		ok(t, err)
		io.WriteString(f, files[i+1])
	}
	ok(t, w.Close())
	return buf.Bytes()
}

func TestACompressedScoreIsUnpacked(t *testing.T) {
	z := newZeus(t)
	data := mxl(t, "META-INF/container.xml", `<container><rootfiles><rootfile full-path="lied/score.xml"/></rootfiles></container>`,
		"lied/score.xml", z.xml)
	out, _, _, err := convert(t, z, t.TempDir(), "input.mxl", data, nil)
	ok(t, err)
	if out.MusicXML != z.xml || len(z.posts("omr")) != 0 {
		t.Fatal("the score inside wasn't the one performed")
	}
	// no container: the first score in the zip that isn't the container's own
	if xml, err := UnpackMXL(mxl(t, "notes.txt", "hello", "a.musicxml", z.xml)); err != nil || xml != z.xml {
		t.Fatalf("without a container: %v", err)
	}
	_, err = UnpackMXL(mxl(t, "notes.txt", "hello"))
	refused(t, err, "no score inside")
	_, err = UnpackMXL(mxl(t, "META-INF/container.xml", `<container><rootfile full-path="gone.xml"/></container>`))
	refused(t, err, "can't be opened")
	_, err = UnpackMXL([]byte("PK\x03\x04 not really"))
	refused(t, err, "can't be opened")
	old := MaxUnpacked
	MaxUnpacked = 10
	defer func() { MaxUnpacked = old }()
	_, err = UnpackMXL(mxl(t, "a.xml", z.xml))
	refused(t, err, "far too big")
}

func TestASongPlaysItsAccompanimentAndFourHandsBothParts(t *testing.T) {
	z := newZeus(t)
	z.xml = musicxml(part{"P1", "Voice", 1}, part{"P2", "Piano", 2})
	_, _, _, err := convert(t, z, t.TempDir(), "input.xml", []byte(z.xml), nil)
	ok(t, err)
	if got := z.sent(t, z.posts("perform")[0])["parts"]; !reflect.DeepEqual(got, []any{"P2"}) {
		t.Fatalf("performed %v", got)
	}
	choice := func(parts ...part) []string {
		found, err := PartsOf(musicxml(parts...))
		ok(t, err)
		return ChooseParts(found)
	}
	if got := choice(part{"P1", "Primo", 2}, part{"P2", "Secondo", 2}); !reflect.DeepEqual(got, []string{"P1", "P2"}) {
		t.Fatalf("four hands: %v", got)
	}
	if got := choice(part{"P1", "Flute", 1}); !reflect.DeepEqual(got, []string{"P1"}) { // the only line there is
		t.Fatalf("one line: %v", got)
	}
}

func TestNoClearPianoPartAsksAndTheChoiceIsUsed(t *testing.T) {
	z := newZeus(t)
	z.xml = musicxml(part{"P1", "Violin I", 1}, part{"P2", "Violin II", 1}, part{"P3", "Cello", 1})
	dir := t.TempDir()
	_, job, _, err := convert(t, z, dir, "input.xml", []byte(z.xml), nil)
	refused(t, err, "which part should the piano play? This score has Violin I, Violin II, Cello")
	if len(job.Parts) != 3 { // found, so the choice can be offered
		t.Fatalf("parts %v", job.Parts)
	}
	_, _, _, err = convert(t, z, dir, "input.xml", []byte(z.xml), &Job{PianoParts: []string{"P1", "P3", "P9"}})
	ok(t, err)
	posts := z.posts("perform")
	if got := z.sent(t, posts[len(posts)-1])["parts"]; !reflect.DeepEqual(got, []any{"P1", "P3"}) {
		t.Fatalf("performed %v", got)
	}
}

func TestARetryPicksUpWhereItStopped(t *testing.T) {
	z := newZeus(t)
	dir := t.TempDir()
	_, job, _, err := convert(t, z, dir, "input.pdf", []byte("%PDF"), nil)
	ok(t, err)
	if job.OmrJob != "" || job.PerformJob != "" { // finished jobs aren't polled again
		t.Fatalf("jobs left on the record: %+v", job)
	}
	z.calls = nil
	_, _, _, err = convert(t, z, dir, "input.pdf", []byte("%PDF"), &Job{PerformJob: "perform-9"})
	ok(t, err)
	if len(z.posts("omr")) != 0 || len(z.posts("perform")) != 0 { // the reading is on disk, the job still running
		t.Fatal("work was sent again")
	}
	if z.calls[0].method != "GET" || z.calls[0].path != "/ai/v1/perform/jobs/perform-9" {
		t.Fatalf("first asked %v", z.calls[0])
	}
}

func TestAJobZeusForgotIsSentAgain(t *testing.T) {
	z := newZeus(t)
	z.gone["perform-9"] = true
	_, _, _, err := convert(t, z, t.TempDir(), "input.xml", []byte(z.xml), &Job{PerformJob: "perform-9"})
	ok(t, err)
	if len(z.posts("perform")) != 1 {
		t.Fatalf("sent %d times", len(z.posts("perform")))
	}
}

func TestSpeedAndStyleAreSentOnlyWhenAsked(t *testing.T) {
	z := newZeus(t)
	_, _, _, err := convert(t, z, t.TempDir(), "input.xml", []byte(z.xml), &Job{Style: "literal", TempoScale: 0.75})
	ok(t, err)
	want := map[string]any{"musicxml": z.xml, "parts": []any{"P1"}, "style": "literal", "seed": 7.0, "tempoScale": 0.75}
	if got := z.sent(t, z.posts("perform")[0]); !reflect.DeepEqual(got, want) {
		t.Fatalf("perform was sent %v", got)
	}
}

func TestFailureDoubtAndFallbackAreReported(t *testing.T) {
	z := newZeus(t)
	z.states["omr"] = []string{"failed"}
	_, job, _, err := convert(t, z, t.TempDir(), "input.pdf", []byte("%PDF"), nil)
	refused(t, err, "no staves")
	if job.OmrJob != "" { // a failed job is not asked about again
		t.Fatalf("the failed job stayed on the record: %q", job.OmrJob)
	}
	z = newZeus(t)
	z.quality = map[string]any{"measures": 40, "low": 9}
	z.perform = with(performance(), map[string]any{"style": "literal", "warnings": []any{"musical unavailable"}})
	_, job, _, err = convert(t, z, t.TempDir(), "b.pdf", []byte("%PDF"), nil)
	ok(t, err)
	if !strings.Contains(job.Warning, "doubtful") || !reflect.DeepEqual(job.Warnings, []string{"musical unavailable"}) {
		t.Fatalf("warning %q, warnings %v", job.Warning, job.Warnings)
	}
	if job.PerformedAs != "literal" || job.Revision != "0123456789ab" {
		t.Fatalf("performed as %q, revision %q", job.PerformedAs, job.Revision)
	}
}

func TestNotConnectedOrUnreadableKind(t *testing.T) {
	z := newZeus(t)
	_, _, _, err := convert(t, z, t.TempDir(), "input.ly", []byte(`\version`), nil)
	refused(t, err, "reads PDF and MusicXML, not .ly")
	z.client.Token = ""
	if New(z.client).Ready() || New(nil).Ready() {
		t.Fatal("ready without a token")
	}
	_, _, _, err = convert(t, z, t.TempDir(), "input.pdf", []byte("%PDF"), nil)
	refused(t, err, "ZEUS_TOKEN")
	if len(z.calls) != 0 {
		t.Fatal("Zeus was asked anyway")
	}
}

func TestBadMusicXMLFailsBeforeZeusIsAsked(t *testing.T) {
	z := newZeus(t)
	_, _, _, err := convert(t, z, t.TempDir(), "input.xml", []byte("<html>not music</html>"), nil)
	refused(t, err, "isn't a score")
	_, _, _, err = convert(t, z, t.TempDir(), "input.xml", []byte("<score-partwise><part-list>"), nil)
	refused(t, err, "isn't a score the piano can read: ")
	_, _, _, err = convert(t, z, t.TempDir(), "input.xml", []byte("<score-partwise></score-partwise>"), nil)
	refused(t, err, "no parts in it")
	if len(z.calls) != 0 {
		t.Fatal("Zeus was asked")
	}
}

func TestAnOutageIsWaitedOutButARefusalIsNot(t *testing.T) {
	z := newZeus(t)
	z.down = 3
	dir := t.TempDir()
	out, _, work, err := convert(t, z, dir, "input.xml", []byte(z.xml), nil)
	ok(t, err)
	if len(out.Perform.Notes) == 0 || len(z.posts("perform")) != 4 { // three refused, then the real one
		t.Fatalf("posted %d times", len(z.posts("perform")))
	}
	ok(t, os.Remove(filepath.Join(work, "score.musicxml")))
	z.down = 1 << 30
	now := time.Unix(0, 0)
	p := New(z.client)
	slept := 0
	p.Sleep = func(d time.Duration) {
		if d != Poll {
			t.Errorf("slept %v between tries", d)
		}
		slept++
	}
	p.Clock = func() time.Time { now = now.Add(time.Minute); return now }
	_, err = p.Convert(filepath.Join(dir, "input.xml"), "xml", &Job{}, work)
	var outage *zeus.Outage
	if !errors.As(err, &outage) || slept == 0 || slept > 12 { // about ten minutes of waiting, not for ever
		t.Fatalf("got %v after %d waits", err, slept)
	}

	z = newZeus(t) // a refusal (Zeus answered, and said no) is final at once
	z.client.Token = "wrong"
	_, _, _, err = convert(t, z, t.TempDir(), "input.xml", []byte(z.xml), nil)
	var no *zeus.Refused
	if !errors.As(err, &no) || len(z.calls) != 1 {
		t.Fatalf("got %v after %d calls", err, len(z.calls))
	}
}

func TestAJobThatNeverFinishesIsGivenUp(t *testing.T) {
	z := newZeus(t)
	z.states["perform"] = []string{"running"}
	dir := t.TempDir()
	must(os.WriteFile(filepath.Join(dir, "input.xml"), []byte(z.xml), 0o644))
	now := time.Unix(0, 0)
	p := New(z.client)
	p.Sleep = func(time.Duration) {}
	p.Clock = func() time.Time { now = now.Add(10 * time.Minute); return now }
	job := &Job{}
	_, err := p.Convert(filepath.Join(dir, "input.xml"), "xml", job, dir)
	refused(t, err, "took too long")
	if job.PerformJob != "perform-1" { // still running at Zeus: a retry asks about it again
		t.Fatalf("the job was forgotten: %q", job.PerformJob)
	}
}

func TestTheFileIsWhatItsBytesSay(t *testing.T) {
	z := newZeus(t)
	_, _, _, err := convert(t, z, t.TempDir(), "input.xml", []byte("%PDF-1.7 a scan saved under the wrong name"), nil)
	ok(t, err)
	if len(z.posts("omr")) != 1 {
		t.Fatal("a PDF named .xml wasn't read")
	}
	for data, want := range map[string]string{"\xef\xbb\xbf<?xml version='1.0'?>": "xml", "PK\x03\x04..": "mxl", "MThd": "",
		"  <score-partwise>": "xml", "%PDF-1.4": "pdf"} {
		if got := Sniff([]byte(data)); got != want {
			t.Errorf("Sniff(%q) = %q, want %q", data, got, want)
		}
	}
}

func TestAClockThatCannotBeTrustedIsNotPlayed(t *testing.T) {
	for _, c := range []struct {
		bad map[string]any
		why string
	}{
		{map[string]any{"barsMs": []any{0.0, 2000.0, 2000.0}}, "keep time"},
		{map[string]any{"barsMs": []any{0.0}}, "keep time"},
		{map[string]any{"measureMap": []any{map[string]any{"index": 1.0, "measure": 2.0}}}, "no time for"},
		{map[string]any{"measureMap": []any{map[string]any{"measure": 2.0}}}, "no time for"},
		{map[string]any{"notes": []any{}}, "no notes"},
		{map[string]any{"notes": []any{map[string]any{"startMs": 5.0, "endMs": 5.0, "pitch": 60.0}}}, "no notes"},
	} {
		_, err := Checked(with(performance(), c.bad))
		refused(t, err, c.why)
	}
	for said, want := range map[float64]float64{9000: 2000, 2600: 2600, 0: 2000} { // far past the last note: no. A chord ringing: yes
		got, err := Checked(with(performance(), map[string]any{"durationMs": said}))
		ok(t, err)
		if got["durationMs"] != want {
			t.Errorf("durationMs %v -> %v, want %v", said, got["durationMs"], want)
		}
	}
	// a note with no length is left out, and the caller's copy is untouched
	p := performance()
	p["notes"] = append(p["notes"].([]any), map[string]any{"startMs": 100.0, "endMs": 100.0, "pitch": 61.0, "velocity": 1.0})
	got, err := Checked(p)
	ok(t, err)
	if len(got["notes"].([]any)) != 2 || len(p["notes"].([]any)) != 3 {
		t.Fatal("the silent note wasn't dropped from the copy alone")
	}
}

func TestTheScoreWithNoteIdsIsTheOneKeptForThePage(t *testing.T) {
	z := newZeus(t)
	marked := strings.ReplaceAll(z.xml, "<note>", `<note id="zn1">`)
	z.marked = &marked
	notes := []any{}
	for _, n := range performance()["notes"].([]any) {
		notes = append(notes, with(n.(map[string]any), map[string]any{"scoreNoteId": "zn1", "scoreTiedIds": []string{"zn2"}}))
	}
	z.perform = with(performance(), map[string]any{"artefacts": map[string]any{"score": "score.musicxml"}, "notes": notes})
	dir := t.TempDir()
	out, _, _, err := convert(t, z, dir, "input.xml", []byte(z.xml), nil)
	ok(t, err)
	if !strings.Contains(out.MusicXML, `id="zn1"`) || out.Perform.Notes[0].ScoreNoteID != "zn1" {
		t.Fatal("the marked score wasn't the one kept")
	}
	if got := z.calls[len(z.calls)-1]; got.path != "/ai/v1/perform/jobs/perform-1/score.musicxml" || got.prio != "deferred" {
		t.Fatalf("the artefact was asked for as %v", got)
	}
	z.marked = nil // the artefact already swept: the ids would point nowhere
	out, _, _, err = convert(t, z, t.TempDir(), "b.xml", []byte(z.xml), nil)
	ok(t, err)
	if strings.Contains(out.MusicXML, `id="zn1"`) || out.Perform.Notes[0].ScoreNoteID != "" || out.Perform.Notes[0].ScoreTiedIDs != nil {
		t.Fatalf("ids that point nowhere were kept: %+v", out.Perform.Notes[0])
	}
	notAScore := "<html/>" // an artefact that isn't a score is no better than none
	z.marked = &notAScore
	out, _, _, err = convert(t, z, t.TempDir(), "c.xml", []byte(z.xml), nil)
	ok(t, err)
	if out.MusicXML != z.xml || out.Perform.Notes[0].ScoreNoteID != "" {
		t.Fatal("a bad artefact was kept")
	}
}

func TestTheReadingKeepsItsPagesAndWhereEachBarIs(t *testing.T) {
	// For the bar editor: the page images (they don't outlive the job at Zeus), each bar's box and
	// how sure the reading was, and the job, which Zeus can be asked about for 14 days.
	z := newZeus(t)
	_, job, work, err := convert(t, z, t.TempDir(), "input.pdf", []byte("%PDF-1.4 scan"), nil)
	ok(t, err)
	var reading map[string]any
	ok(t, json.Unmarshal([]byte(read(t, filepath.Join(work, "reading.json"))), &reading))
	want := map[string]any{"job": "omr-1", "pages": 2.0, "pageDpi": 300.0, "kept": []any{1.0, 2.0}, "realised": []any{},
		"warnings": []any{"read twice"},
		"measures": []any{map[string]any{"part": "P1", "number": 1.0, "page": 1.0, "bbox": []any{10.0, 20.0, 300.0, 80.0},
			"confidence": 0.4, "flags": []any{"no voice reaches the bar line"}}}}
	if !reflect.DeepEqual(reading, want) {
		t.Fatalf("reading.json is %v", reading)
	}
	if read(t, filepath.Join(work, "pages", "1.png")) != "\x89PNG page 1.png" || read(t, filepath.Join(work, "pages", "2.png")) != "\x89PNG page 2.png" {
		t.Fatal("the pages weren't kept")
	}
	rec, _ := json.Marshal(job.Reading)
	if string(rec) != `{"measures":40,"low":1,"pages":2,"notes":["read twice"]}` {
		t.Fatalf("the record's reading is %s", rec)
	}
	var back ReadingFile // what the store reads it as
	ok(t, json.Unmarshal([]byte(read(t, filepath.Join(work, "reading.json"))), &back))
	if back.Job != "omr-1" || !reflect.DeepEqual(back.Kept, []int{1, 2}) || back.Measures[0].Part != "P1" || back.Measures[0].Confidence != 0.4 {
		t.Fatalf("read back as %+v", back)
	}
}

func TestPagesZeusNoLongerHasDontStopTheScore(t *testing.T) {
	z := newZeus(t)
	z.pagesGone = true
	out, _, work, err := convert(t, z, t.TempDir(), "input.pdf", []byte("%PDF-1.4 scan"), nil)
	ok(t, err)
	if len(out.Perform.Notes) == 0 || !strings.Contains(read(t, filepath.Join(work, "reading.json")), `"kept":[]`) {
		t.Fatal("the score didn't survive its pages")
	}
	if _, err := os.Stat(filepath.Join(work, "pages", "1.png")); !os.IsNotExist(err) {
		t.Fatal("a page that couldn't be fetched was written")
	}
}

func TestANotationFileHasNoReading(t *testing.T) {
	z := newZeus(t)
	_, job, work, err := convert(t, z, t.TempDir(), "input.musicxml", []byte(z.xml), nil)
	ok(t, err)
	if _, err := os.Stat(filepath.Join(work, "reading.json")); !os.IsNotExist(err) || job.Reading != nil {
		t.Fatal("a notation file was given a reading")
	}
}

func TestPartsAreFoundAsPrinted(t *testing.T) {
	xml := `<?xml version="1.0" encoding="ISO-8859-1"?>
<!DOCTYPE score-partwise PUBLIC "-//Recordare//DTD MusicXML 4.0 Partwise//EN" "http://www.musicxml.org/dtds/partwise.dtd">
<score-partwise xmlns="urn:x"><part-list>
 <score-part id="P1"><part-name>  Piano
   forte </part-name></score-part>
 <score-part id="P2"><score-instrument><part-name>not this</part-name></score-instrument></score-part>
</part-list>
<part id="P1"><measure number="1"><note><staff>1</staff></note><note><staff> 3 </staff></note><note><staff>x</staff></note></measure></part>
<part id="P9"><measure number="1"><attributes><staves>4</staves></attributes></measure></part>
</score-partwise>`
	got, err := PartsOf(xml)
	ok(t, err)
	if !reflect.DeepEqual(got, []Part{{"P1", "Piano forte", 3}, {"P2", "", 1}}) {
		t.Fatalf("got %+v", got)
	}
	if ChooseParts([]Part{{"P1", "Violin", 1}, {"P2", "Cello", 1}}) != nil {
		t.Fatal("a choice was made where there is none")
	}
}

func TestZeusAnsweringNonsenseIsSaid(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "<html>") }))
	defer srv.Close()
	z := newZeus(t)
	dir := t.TempDir()
	must(os.WriteFile(filepath.Join(dir, "input.xml"), []byte(z.xml), 0o644))
	p := New(&zeus.Client{URL: srv.URL, Token: "t"})
	p.Sleep = func(time.Duration) {}
	_, err := p.Convert(filepath.Join(dir, "input.xml"), "xml", &Job{}, dir)
	refused(t, err, "Zeus's reply made no sense")
}

func TestTheReaderIsToldWhatThePageHoldsAndNothingWhenThatIsNotKnown(t *testing.T) {
	// The hint is about the page, not about what the piano plays: a violin-and-piano score sent as
	// "pianoform" passes Zeus's check in silence when the violin line is missing from the reading.
	for layout, want := range map[string]string{"piano": "pianoform", "solo-with-piano": "solo-with-piano", "": ""} {
		z := newZeus(t)
		_, job, _, err := convert(t, z, t.TempDir(), "input.pdf", []byte("%PDF-1.4 scan"), &Job{Layout: layout})
		ok(t, err)
		body := z.posts("omr")[0].body
		if want == "" && bytes.Contains(body, []byte(`name="hint"`)) {
			t.Fatalf("a hint was sent for a page nobody described: %q", body)
		}
		if want != "" && !bytes.Contains(body, []byte("name=\"hint\"\r\n\r\n"+want+"\r\n")) {
			t.Fatalf("layout %q: the reading was asked for with %q", layout, body)
		}
		if job.Reading == nil || len(job.Reading.Notes) != 1 || job.Reading.Notes[0] != "read twice" {
			t.Fatalf("the reader's own notes were not kept: %+v", job.Reading)
		}
	}
}

func TestAScoreThatNamesNobodyIsToldItsComposer(t *testing.T) {
	bare := `<score-partwise version="4.0"><part-list><score-part id="P1"/></part-list><part id="P1"/></score-partwise>`
	for _, c := range []struct{ name, score, by, want string }{
		{"a reading: named before the part list", bare, "Oskar Rieding",
			`<score-partwise version="4.0"><identification><creator type="composer">Oskar Rieding</creator></identification><part-list>`},
		{"an identification without a composer gains one", strings.Replace(bare, "<part-list>", `<identification><rights>CC0</rights></identification><part-list>`, 1), "Fanny Hensel",
			`<identification><creator type="composer">Fanny Hensel</creator><rights>CC0</rights></identification>`},
		{"a name is written safely", bare, "Smith & <Sons>", `<creator type="composer">Smith &amp; &lt;Sons&gt;</creator>`},
		{"before the page defaults, where MusicXML wants it", strings.Replace(bare, "<part-list>", `<defaults/><credit/><part-list>`, 1), "Bach",
			`</identification><defaults/><credit/><part-list>`},
	} {
		if got := WithComposer(c.score, c.by); !strings.Contains(got, c.want) {
			t.Errorf("%s: got %s", c.name, got)
		}
	}
	named := strings.Replace(bare, "<part-list>", `<identification><creator type="composer">Franz Schubert</creator></identification><part-list>`, 1)
	for name, c := range map[string][2]string{"the score's own composer stands": {named, "Somebody Else"}, "nobody known": {bare, ""},
		"unknown is not a name": {bare, "Unknown composer"}} {
		if got := WithComposer(c[0], c[1]); got != c[0] {
			t.Errorf("%s: the score was changed to %s", name, got)
		}
	}
	// and it is what Zeus is sent
	z := newZeus(t)
	_, _, _, err := convert(t, z, t.TempDir(), "input.pdf", []byte("%PDF-1.4 scan"), &Job{By: "Oskar Rieding"})
	ok(t, err)
	if body := string(z.posts("perform")[0].body); !strings.Contains(body, `creator type=\"composer\"\u003eOskar Rieding`) && !strings.Contains(body, `creator type=\"composer\">Oskar Rieding`) {
		t.Fatalf("perform was sent %s", body)
	}
}

func TestAPageIsDoubtedOnThePartsThePianoPlays(t *testing.T) {
	// The Rieding once its violin line is read: 14 of the violin's 84 bars are left silent, every
	// bar of the piano part is sound. That is no doubt about what the piano plays.
	violinAndPiano := &Reading{Measures: 168.0, Low: 14.0, Parts: []PartRead{{"P2", 84, 14}, {"P1", 84, 0}}}
	if doubted(violinAndPiano, []string{"P1"}) {
		t.Fatal("the piano's own part was read well, yet the reading is called doubtful")
	}
	if !doubted(violinAndPiano, []string{"P2"}) {
		t.Fatal("playing the violin part, its unread bars count")
	}
	whole := &Reading{Measures: 106.0, Low: 20.0} // no account by part: the page as a whole
	if !doubted(whole, []string{"P1"}) || doubted(&Reading{Measures: 106.0, Low: 6.0}, []string{"P1"}) || doubted(nil, nil) {
		t.Fatal("judged on the whole page when the reader gives no account by part")
	}
}
