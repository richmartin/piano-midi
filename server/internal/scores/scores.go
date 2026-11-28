// Package scores is the sheet music the piano plays: what the Scores browser imports, and the
// pipeline's results.
//
// A score comes from a source (fetched by the server itself), from a person (an upload: a PDF
// downloaded from IMSLP, say) or ready-made from another app (a handoff: a MIDI file, perhaps with
// its MusicXML). An import is queued and sent through the sheet-music -> performance pipeline
// (package pipeline: Zeus reads and performs it); what comes back is kept here, and the score
// becomes a work like any other.
//
// Layout under <dir>/scores/:
//
//	index.json                    id -> the score's record
//	<id>/input.<ext>              the file it was made from
//	<id>/score.musicxml           the score as read (and as corrected since, bar by bar)
//	<id>/score.asread.musicxml    what Zeus first read, once a bar has been corrected
//	<id>/sheet.musicxml           Zeus's copy with an id on every note: the one the page draws
//	<id>/perform.json             Zeus's performance: what is played
//	<id>/reading.json, pages/     where each bar is on the pages it was read from (a PDF only)
//	<id>.mid                      a handoff's MIDI file, as it came
//
// One score converts at a time, in a goroutine of its own (Run), so a long PDF never holds up
// anything else. States survive a restart: anything left "converting" is queued again.
package scores

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"piano/internal/bars"
	"piano/internal/music"
	"piano/internal/pipeline"
)

// MaxInput is the biggest file fetched for a score: a 100-page scan; anything bigger isn't a
// piano piece.
var MaxInput = 40 * 1024 * 1024

// Idle is how long the queue sleeps when nothing wakes it.
var Idle = 60 * time.Second

// doubt: a bar read with less confidence than this is doubtful (as in Saxy).
const doubt = 0.6

// The states of a record.
const (
	Queued     = "queued"
	Converting = "converting"
	Ready      = "ready"
	Failed     = "failed"
)

// Record is what is known of one score, written to index.json and sent to the page under these
// names. The first fourteen are always written (null when not known); the rest only once set.
type Record struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Composer string   `json:"composer"`
	Detail   string   `json:"detail"`
	Source   string   `json:"source"` // "upload", a source's name, or the app that handed it over
	Ref      *string  `json:"ref"`    // the source's own name for it
	Page     *string  `json:"page"`   // where it can be seen at the source
	Licence  *string  `json:"licence"`
	Input    string   `json:"input"` // the kind of file it was made from: "pdf", "mxl", …; "mid" for a handoff
	State    string   `json:"state"`
	Error    *string  `json:"error"`    // why it failed
	Added    float64  `json:"added"`    // seconds since 1970
	Done     *float64 `json:"done"`     // when it was last performed (or failed)
	Duration *float64 `json:"duration"` // seconds

	// what was asked of the pipeline and what it noted: style, tempo_scale, piano_parts, parts,
	// omr_job, perform_job, warning, warnings, reading, performed_as, revision
	pipeline.Job

	Sheet        bool        `json:"sheet,omitempty"` // there is a printed score to follow
	Hands        []int       `json:"hands,omitempty"` // the staves that can be played alone
	Tempo        *float64    `json:"tempo,omitempty"`
	WrittenTempo *float64    `json:"written_tempo,omitempty"`
	Refresh      bool        `json:"refresh,omitempty"`     // waiting to be performed again
	Again        bool        `json:"again,omitempty"`       // being performed again right now (it stays ready and playable)
	Edited       [][2]string `json:"edited,omitempty"`      // the bars corrected by hand: [part, number]
	Performance  any         `json:"performance,omitempty"` // a handoff's own note of how it was made
	// Unnamed says which of the title and composer nobody gave when the score was brought ("title",
	// "composer"): the page's own, once it has been read, takes their place.
	Unnamed []string `json:"unnamed,omitempty"`
}

// Item is a score to import: a search result the server can fetch (Formats: kind -> https URL),
// or what is said of an upload.
type Item struct {
	Title    string            `json:"title"`
	Composer string            `json:"composer"`
	Detail   string            `json:"detail"`
	Source   string            `json:"source"`
	Ref      string            `json:"ref"`
	Page     string            `json:"page"`
	Licence  string            `json:"licence"`
	Formats  map[string]string `json:"formats"`
	// Layout is what the printed page holds, when it is known: "piano" (piano alone),
	// "solo-with-piano" (a voice or an instrument above a piano part), or "" (not said). Zeus's
	// reader is told, so it can say when a part is missing from what it read.
	Layout string `json:"layout"`
	// Timing and Dynamics, when given, are how far the first performance is asked to bend (0 to 3;
	// see Ask). Nil: Zeus's own choice for the music.
	Timing   *float64 `json:"timing"`
	Dynamics *float64 `json:"dynamics"`
}

// Handoff is what another app says of a performance it made.
type Handoff struct {
	Title       string        `json:"title"`
	Composer    string        `json:"composer"`
	Detail      string        `json:"detail"`
	Source      HandoffSource `json:"source"`
	Performance any           `json:"performance"`
}

// HandoffSource is where a handoff came from. Kind is the app ("saxy" when not said); the same
// Kind and Ref again replaces the score.
type HandoffSource struct {
	Kind    string `json:"kind"`
	Ref     string `json:"ref"`
	Page    string `json:"page"`
	URL     string `json:"url"`
	Licence string `json:"licence"`
}

// ConvertFunc is the pipeline (pipeline.Pipeline.Convert): the file at path, of that kind, into
// the score and its performance. job is the record's own, read and written; workdir the score's
// folder.
type ConvertFunc func(path, kind string, job *pipeline.Job, workdir string) (pipeline.Result, error)

// Store is the scores and their queue. The exported fields are set before it is used.
type Store struct {
	// Fetch gets a score from a source (the caller's, which knows about the sources' URLs).
	// Nil: nothing can be fetched.
	Fetch func(url string) ([]byte, error)
	// AlsoFrom is a URL prefix scores may be fetched from besides https ones. Empty outside tests,
	// where the sources are stand-ins on this machine.
	AlsoFrom string
	// Canonical is the catalogue's spelling of a composer's name. Nil: the name as given.
	Canonical func(name string) string
	// MidiDuration measures a handoff's MIDI file, in seconds (an error refuses the file).
	// Nil: the length is not known, and recorded as 0.
	MidiDuration func(midi []byte) (float64, error)
	// OnChange is called after a score turns ready (the library is made again).
	OnChange func()
	// Accepts is the input kinds the pipeline takes, best first.
	Accepts []string
	// Now is the clock.
	Now func() time.Time

	dir     string // <root>/scores
	convert ConvertFunc
	mu      sync.Mutex
	items   map[string]*Record
	wake    chan struct{}
}

// New opens the scores under dir (the data root; everything is kept in dir/scores).
func New(dir string, convert ConvertFunc) *Store {
	s := &Store{Accepts: pipeline.Accepts, Now: time.Now, dir: filepath.Join(dir, "scores"), convert: convert,
		items: map[string]*Record{}, wake: make(chan struct{}, 1)}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		log.Printf("scores: %v", err)
	}
	index := filepath.Join(s.dir, "index.json")
	if data, err := os.ReadFile(index); err == nil {
		if err := json.Unmarshal(data, &s.items); err != nil || s.items == nil {
			// corrupt: keep a copy for the post-mortem and carry on with none
			log.Printf("scores: %s can't be read (%v); set aside as index.json.corrupt", index, err)
			os.Rename(index, index+".corrupt")
			s.items = map[string]*Record{}
		}
	} else if !os.IsNotExist(err) {
		log.Printf("scores: %v", err)
	}
	for id, r := range s.items {
		if r == nil {
			delete(s.items, id)
		} else if r.State == Converting { // a restart part way through: try again
			r.State = Queued
		} else if r.Again { // likewise one that was being performed again
			r.Again, r.Refresh = false, true
		}
	}
	return s
}

// --- the record -------------------------------------------------------------------------

func (s *Store) save() error {
	data, err := json.MarshalIndent(s.items, "", " ")
	if err != nil {
		return err
	}
	return pipeline.WriteAtomic(filepath.Join(s.dir, "index.json"), append(data, '\n'))
}

func (s *Store) now() float64 { return float64(s.Now().UnixNano()) / 1e9 }

func (s *Store) newID(title string) string {
	base := "score-" + slug(title)
	id := base
	for n := 2; s.items[id] != nil; n++ {
		id = base + "-" + strconv.Itoa(n)
	}
	return id
}

// clone is a record nobody else holds: the caller may keep it while the store moves on.
func clone(r *Record) Record {
	c := *r
	c.PianoParts = append([]string(nil), r.PianoParts...)
	c.Parts = append([]pipeline.Part(nil), r.Parts...)
	c.Warnings = append([]string(nil), r.Warnings...)
	c.Hands = append([]int(nil), r.Hands...)
	c.Edited = append([][2]string(nil), r.Edited...)
	return c
}

// List is every score, the newest first.
func (s *Store) List() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Record, 0, len(s.items))
	for _, r := range s.items {
		out = append(out, clone(r))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Added != out[j].Added {
			return out[i].Added > out[j].Added
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Ready is the scores that can be played.
func (s *Store) Ready() []Record {
	var out []Record
	for _, r := range s.List() {
		if r.State == Ready {
			out = append(out, r)
		}
	}
	return out
}

// Get is one score's record.
func (s *Store) Get(id string) (Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.items[id]; r != nil {
		return clone(r), true
	}
	return Record{}, false
}

var validID = regexp.MustCompile(`^score-[a-z0-9-]+$`)

func noSuch(id string) error { return fmt.Errorf("no such score '%s'", id) }

// MidiPath is where a handoff's MIDI file is (or would be). The id is checked: nothing outside
// scores/ can be named.
func (s *Store) MidiPath(id string) (string, error) {
	if !validID.MatchString(id) {
		return "", noSuch(id)
	}
	return filepath.Join(s.dir, id+".mid"), nil
}

// Perform is the score's performance, or nil when there is only its MIDI file to play (a handoff).
// Which hands play is the device's business.
func (s *Store) Perform(id string) (*music.Perform, error) {
	if !validID.MatchString(id) {
		return nil, noSuch(id)
	}
	data, err := os.ReadFile(filepath.Join(s.dir, id, "perform.json"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p := &music.Perform{}
	if err := json.Unmarshal(data, p); err != nil {
		return nil, fmt.Errorf("the performance of %s can't be read: %w", id, err)
	}
	return p, nil
}

// PagePath is the image of page n of the PDF a score was read from, when it was kept.
func (s *Store) PagePath(id string, n int) (string, bool) {
	if !validID.MatchString(id) || n < 1 {
		return "", false
	}
	path := filepath.Join(s.dir, id, "pages", strconv.Itoa(n)+".png")
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	return path, true
}

// Doubts is what the bar editor is told of a reading: how many pages, which of their images
// were kept, and the bars the reader was unsure of, each [part, number].
type Doubts struct {
	Pages    int         `json:"pages"`
	Kept     []int       `json:"kept"`
	Doubtful [][2]string `json:"doubtful"`
}

// SheetReply is the printed score and the clock of its performance, for the page that follows it.
type SheetReply struct {
	ID          string          `json:"id"`
	Title       string          `json:"title"`
	Composer    string          `json:"composer"`
	MusicXML    string          `json:"musicxml"`
	Performance *music.Sheet    `json:"performance"` // null: there is only a MIDI file
	Parts       []pipeline.Part `json:"parts"`
	PianoParts  []string        `json:"piano_parts"`
	Style       string          `json:"style"`
	TempoScale  float64         `json:"tempo_scale"`
	// for the bar editor: which bars were doubted, which have been corrected, whether it can be done
	Reading     *Doubts     `json:"reading"` // null for a score that came as a notation file
	Edited      [][2]string `json:"edited"`
	Correctable bool        `json:"correctable"`
	Performed   *float64    `json:"performed"`
	// how far the performance was asked to bend (null: Zeus's norm for the music), whether it can
	// be asked again, and what Zeus said of how it played it
	Timing   *float64 `json:"timing"`
	Dynamics *float64 `json:"dynamics"`
	Ours     bool     `json:"ours"`
	Warnings []string `json:"warnings"`
}

// Sheet is what the score page needs.
func (s *Store) Sheet(id string) (SheetReply, error) {
	rec, found := s.Get(id)
	if !found {
		return SheetReply{}, noSuch(id)
	}
	var xml []byte
	var err error
	for _, name := range []string{"sheet.musicxml", "score.musicxml"} { // Zeus's marked copy, else the score as read
		if xml, err = os.ReadFile(filepath.Join(s.dir, id, name)); err == nil {
			break
		}
	}
	if err != nil {
		return SheetReply{}, errors.New("there is no printed score for this one, only its performance")
	}
	perform, err := s.Perform(id)
	if err != nil {
		return SheetReply{}, err
	}
	reading, err := s.reading(id)
	if err != nil {
		return SheetReply{}, err
	}
	out := SheetReply{ID: id, Title: rec.Title, Composer: rec.Composer, MusicXML: string(xml), Parts: rec.Parts,
		PianoParts: rec.PianoParts, Style: rec.Style, TempoScale: rec.TempoScale, Edited: rec.Edited,
		Correctable: s.correctable(&rec), Performed: rec.Done,
		Timing: rec.Timing, Dynamics: rec.Dynamics, Ours: ours(&rec, "performed again") == nil, Warnings: append([]string{}, rec.Warnings...)}
	if perform != nil {
		sheet := music.SheetOf(perform)
		out.Performance = &sheet
	}
	if reading != nil {
		out.Reading = &Doubts{Pages: whole(reading.Pages), Kept: reading.Kept, Doubtful: [][2]string{}}
		if out.Reading.Kept == nil {
			out.Reading.Kept = []int{}
		}
		for _, m := range reading.Measures {
			if m.Confidence < doubt {
				out.Reading.Doubtful = append(out.Reading.Doubtful, [2]string{m.Part, number(m.Number)})
			}
		}
	}
	if out.Parts == nil { // (the page reads lists, never null)
		out.Parts = []pipeline.Part{}
	}
	if out.PianoParts == nil {
		out.PianoParts = []string{}
	}
	if out.Edited == nil {
		out.Edited = [][2]string{}
	}
	if out.Style == "" {
		out.Style = pipeline.Styles[0]
	}
	if out.TempoScale == 0 {
		out.TempoScale = 1
	}
	return out, nil
}

// reading is the score's reading.json, nil when it was never read from a page.
func (s *Store) reading(id string) (*pipeline.ReadingFile, error) {
	data, err := os.ReadFile(filepath.Join(s.dir, id, "reading.json"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r := &pipeline.ReadingFile{}
	if err := json.Unmarshal(data, r); err != nil {
		return nil, fmt.Errorf("the reading of %s can't be read: %w", id, err)
	}
	return r, nil
}

// number is a bar's number as text, however the reading wrote it (1 or "1"; "X2" stays "X2").
func number(v any) string {
	switch n := v.(type) {
	case string:
		return n
	case float64:
		return strconv.FormatFloat(n, 'f', -1, 64)
	}
	return ""
}

func whole(v any) int {
	f, _ := v.(float64)
	return int(f)
}

// --- adding -------------------------------------------------------------------------------

func opt(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func val(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// cut is text with the space around it gone, no longer than most letters, or instead if empty.
func cut(text, instead string, most int) string {
	if text == "" {
		text = instead
	}
	text = strings.TrimSpace(text)
	if r := []rune(text); len(r) > most {
		text = string(r[:most])
	}
	return text
}

func (s *Store) composer(name string) string {
	name = cut(name, "Unknown Composer", 80)
	if s.Canonical != nil {
		return s.Canonical(name)
	}
	return name
}

var printedDates = regexp.MustCompile(`\s*\([^)]*\d[^)]*\)\s*$`) // "(1840-1918)" after a printed name

// nameFromThePage gives a score nobody named the title and composer its own page prints, once
// Zeus has read them. What a person typed is never replaced.
func (s *Store) nameFromThePage(r *Record) {
	if r.Reading == nil || len(r.Unnamed) == 0 {
		return
	}
	var still []string
	for _, what := range r.Unnamed {
		switch {
		case what == "title" && strings.TrimSpace(r.Reading.Title) != "":
			r.Title = cut(r.Reading.Title, "Untitled", 120)
		case what == "composer" && strings.TrimSpace(r.Reading.Composer) != "":
			r.Composer = s.composer(printedDates.ReplaceAllString(r.Reading.Composer, ""))
		default:
			still = append(still, what)
		}
	}
	r.Unnamed = still
}

func (s *Store) accepts(kind string) bool {
	for _, k := range s.Accepts {
		if k == kind {
			return true
		}
	}
	return false
}

func (s *Store) wakeUp() {
	select {
	case s.wake <- struct{}{}:
	default: // already told
	}
}

func (s *Store) add(data []byte, kind string, meta Item) (Record, error) {
	for name, v := range map[string]*float64{"timing": meta.Timing, "dynamics": meta.Dynamics} {
		if v != nil && !(*v >= 0 && *v <= 3) {
			return Record{}, fmt.Errorf("%s is from 0 to 3 (0 as written, 1 the norm for this music)", name)
		}
	}
	if _, known := pipeline.Layouts[meta.Layout]; meta.Layout != "" && !known {
		return Record{}, fmt.Errorf("layout %q is not piano or solo-with-piano (leave it out when it isn't known)", meta.Layout)
	}
	if !s.accepts(kind) {
		return Record{}, fmt.Errorf("the pipeline can't read a .%s file (it takes .%s)", kind, strings.Join(s.Accepts, ", ."))
	}
	if len(data) == 0 {
		return Record{}, errors.New("the file is empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	title := meta.Title
	if title == "" {
		title = "score"
	}
	id := s.newID(title)
	if err := os.MkdirAll(filepath.Join(s.dir, id), 0o755); err != nil {
		return Record{}, err
	}
	if err := pipeline.WriteAtomic(filepath.Join(s.dir, id, "input."+kind), data); err != nil {
		return Record{}, err
	}
	source := meta.Source
	if source == "" {
		source = "upload"
	}
	rec := &Record{ID: id, Title: cut(meta.Title, "Untitled", 120), Composer: s.composer(meta.Composer), Detail: meta.Detail,
		Source: source, Ref: opt(meta.Ref), Page: opt(meta.Page), Licence: opt(meta.Licence), Input: kind, State: Queued,
		Added: s.now()}
	rec.Layout = meta.Layout
	rec.Timing, rec.Dynamics = dial(meta.Timing), dial(meta.Dynamics)
	s.items[id] = rec
	if err := s.save(); err != nil {
		delete(s.items, id)
		return Record{}, err
	}
	s.wakeUp()
	return clone(rec), nil
}

// AddItem imports a search result the server can fetch: the best format the pipeline takes.
func (s *Store) AddItem(item Item) (Record, error) {
	kind := ""
	for _, k := range s.Accepts {
		if _, has := item.Formats[k]; has {
			kind = k
			break
		}
	}
	if kind == "" {
		return Record{}, errors.New("the piano can't fetch this one: download it from the source's page and import the file")
	}
	url := item.Formats[kind]
	if !strings.HasPrefix(url, "https://") && !(s.AlsoFrom != "" && strings.HasPrefix(url, s.AlsoFrom)) {
		return Record{}, errors.New("only https sources")
	}
	if s.Fetch == nil {
		return Record{}, errors.New("the piano can't fetch scores from here (nothing to fetch them with)")
	}
	data, err := s.Fetch(url)
	if err != nil {
		return Record{}, err
	}
	if len(data) > MaxInput {
		return Record{}, errors.New("that file is too big for a piano score")
	}
	return s.add(data, kind, item)
}

var dashes = regexp.MustCompile(`[_-]+`)

// AddUpload imports a file someone chose. Its kind is its name's ending; its title, unless said,
// is its name.
func (s *Store) AddUpload(name string, data []byte, meta Item) (Record, error) {
	stem, kind := name, ""
	if dot := strings.LastIndex(name, "."); dot >= 0 {
		stem, kind = name[:dot], strings.ToLower(name[dot+1:])
	}
	var unnamed []string
	if meta.Title == "" {
		meta.Title = dashes.ReplaceAllString(stem, " ")
		unnamed = append(unnamed, "title")
	}
	if strings.TrimSpace(meta.Composer) == "" {
		unnamed = append(unnamed, "composer")
	}
	meta.Source = "upload"
	rec, err := s.add(data, kind, meta)
	if err != nil || len(unnamed) == 0 {
		return rec, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.items[rec.ID]; r != nil {
		r.Unnamed = unnamed
		rec.Unnamed = unnamed
		if err := s.save(); err != nil {
			return rec, err
		}
	}
	return rec, nil
}

// AddReady takes a performance made elsewhere (Saxy's "Keep on the piano"), as a MIDI file and
// perhaps the score it was made from: ready at once. The same source and ref again (performed
// again there) replaces the MIDI under the same id.
func (s *Store) AddReady(meta Handoff, midi, musicxml []byte) (Record, error) {
	if !bytes.HasPrefix(midi, []byte("MThd")) {
		return Record{}, errors.New("that isn't a MIDI file")
	}
	duration := 0.0
	if s.MidiDuration != nil {
		var err error
		if duration, err = s.MidiDuration(midi); err != nil {
			return Record{}, err
		}
	}
	kind := meta.Source.Kind
	if kind == "" {
		kind = "saxy"
	}
	ref := meta.Source.Ref
	page := meta.Source.Page
	if page == "" {
		page = meta.Source.URL
	}
	s.mu.Lock()
	var rec *Record
	for _, r := range s.items {
		if ref != "" && r.Source == kind && r.Ref != nil && *r.Ref == ref {
			rec = r
		}
	}
	isNew := rec == nil
	if isNew {
		title := meta.Title
		if title == "" {
			title = "score"
		}
		rec = &Record{ID: s.newID(title), Added: s.now()}
	}
	err := os.MkdirAll(filepath.Join(s.dir, rec.ID), 0o755)
	if err == nil && len(musicxml) > 0 {
		err = pipeline.WriteAtomic(filepath.Join(s.dir, rec.ID, "score.musicxml"), musicxml)
	}
	if err == nil {
		err = pipeline.WriteAtomic(filepath.Join(s.dir, rec.ID+".mid"), midi)
	}
	if err == nil {
		done, length := s.now(), math.Round(duration*10)/10
		rec.Title, rec.Composer, rec.Detail = cut(meta.Title, "Untitled", 120), s.composer(meta.Composer), meta.Detail
		rec.Source, rec.Ref, rec.Page, rec.Licence = kind, opt(ref), opt(page), opt(meta.Source.Licence)
		rec.Input, rec.State, rec.Error, rec.Done, rec.Duration = "mid", Ready, nil, &done, &length
		rec.Performance = meta.Performance
		s.items[rec.ID] = rec
		if err = s.save(); err != nil && isNew {
			delete(s.items, rec.ID)
		}
	}
	out := clone(rec)
	s.mu.Unlock()
	if err != nil {
		return Record{}, err
	}
	if s.OnChange != nil {
		s.OnChange()
	}
	return out, nil
}

// Retry queues a failed score again. The pipeline continues from what it had (the reading, a
// job still running at Zeus).
func (s *Store) Retry(id string) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.items[id]
	if r == nil || r.State != Failed {
		return Record{}, errors.New("only a failed score can be tried again")
	}
	r.State, r.Error = Queued, nil
	if err := s.save(); err != nil {
		return Record{}, err
	}
	s.wakeUp()
	return clone(r), nil
}

// ours refuses (in words ending "can be <what>") a score the pipeline didn't perform, or hasn't yet.
func ours(r *Record, what string) error {
	if r == nil || (r.State != Ready && r.State != Failed) || r.Source == "saxy" || r.Input == "" || r.Input == "mid" {
		return fmt.Errorf("only a score the piano performed itself can be %s", what)
	}
	return nil
}

// Refresh performs a score again: a different style or speed, other parts, or simply Zeus's
// current way of playing it. Nil for style, tempoScale or pianoParts leaves that as it was (an
// empty pianoParts is refused: something must play). The reading is kept (only the performance is
// redone) and the score stays playable as it was until the new performance is in.
// Ask is what can be asked afresh of a score's performance; what is left nil stays as it was.
type Ask struct {
	Style      *string  // "musical" or "literal"
	TempoScale *float64 // 0.25 to 4: the whole piece faster or slower than written
	PianoParts []string // which parts the piano plays
	Timing     *float64 // 0 to 3: how far the tempo bends (0 as written, 1 the norm for this music)
	Dynamics   *float64 // 0 to 3: how far loudness is shaped
}

func (s *Store) Refresh(id string, ask Ask) (Record, error) {
	style, tempoScale, pianoParts := ask.Style, ask.TempoScale, ask.PianoParts
	for name, v := range map[string]*float64{"timing": ask.Timing, "dynamics": ask.Dynamics} {
		if v != nil && !(*v >= 0 && *v <= 3) {
			return Record{}, fmt.Errorf("%s is from 0 to 3 (0 as written, 1 the norm for this music)", name)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.items[id]
	if err := ours(r, "performed again"); err != nil {
		return Record{}, err
	}
	if style != nil && *style != "musical" && *style != "literal" {
		return Record{}, errors.New("style is musical or literal")
	}
	if tempoScale != nil && !(*tempoScale >= 0.25 && *tempoScale <= 4) {
		return Record{}, errors.New("tempo_scale is from 0.25 to 4")
	}
	if pianoParts != nil {
		known, names := map[string]bool{}, []string{}
		for _, p := range r.Parts {
			known[p.ID] = true
			names = append(names, "'"+p.ID+"'")
		}
		sort.Strings(names)
		bad := len(pianoParts) == 0
		for _, id := range pianoParts {
			bad = bad || !known[id]
		}
		if bad {
			return Record{}, fmt.Errorf("piano_parts must be some of [%s]", strings.Join(names, ", "))
		}
	}
	if style != nil {
		r.Style = *style
	}
	if tempoScale != nil {
		r.TempoScale = math.Round(*tempoScale*1000) / 1000
	}
	if pianoParts != nil {
		r.PianoParts = append([]string(nil), pianoParts...)
	}
	if ask.Timing != nil {
		v := math.Round(*ask.Timing*100) / 100
		r.Timing = &v
	}
	if ask.Dynamics != nil {
		v := math.Round(*ask.Dynamics*100) / 100
		r.Dynamics = &v
	}
	r.Refresh, r.Error = true, nil
	r.PerformJob = "" // a job for the old settings isn't the one wanted
	if r.State == Failed {
		r.State = Queued
	}
	if err := s.save(); err != nil {
		return Record{}, err
	}
	s.wakeUp()
	return clone(r), nil
}

// Reimport makes a new score from the file this one was made from, with the same source details:
// a fresh reading and performance (the pipeline improved), without the source being reachable.
// The old score stays until it's removed.
func (s *Store) Reimport(id string, layout *string) (Record, error) {
	r, found := s.Get(id)
	if !found {
		return Record{}, noSuch(id)
	}
	if r.Source == "saxy" || r.Input == "" || r.Input == "mid" {
		return Record{}, errors.New("only a score the piano sent to the pipeline can be imported again")
	}
	data, err := os.ReadFile(filepath.Join(s.dir, id, "input."+r.Input))
	if err != nil {
		return Record{}, err
	}
	was := r.Layout
	if layout != nil { // read again as something else: the page was described wrongly, or not at all
		was = *layout
	}
	return s.add(data, r.Input, Item{Title: r.Title, Composer: r.Composer, Detail: r.Detail, Source: r.Source,
		Ref: val(r.Ref), Page: val(r.Page), Licence: val(r.Licence), Layout: was})
}

// Remove forgets a score, with the file it was made from and everything made of it.
func (s *Store) Remove(id string) error {
	s.mu.Lock()
	r := s.items[id]
	if r == nil {
		s.mu.Unlock()
		return noSuch(id)
	}
	delete(s.items, id)
	err := s.save()
	if err != nil {
		s.items[id] = r
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if path, err := s.MidiPath(id); err == nil { // (MidiPath checks the id: nothing outside scores/)
		os.Remove(path)
		os.RemoveAll(filepath.Join(s.dir, id))
	}
	return nil
}

// --- correcting a bar (package bars: Saxy's barpencil does the editing) ---------------------

// Print is where a bar is on the page Zeus read, and how sure the reading was.
type Print struct {
	Page       any      `json:"page"`
	BBox       any      `json:"bbox"`
	Confidence float64  `json:"confidence"`
	Doubtful   bool     `json:"doubtful"`
	Flags      []string `json:"flags"` // why the reader doubted it
}

// BarWritten is the answer to a written bar: the bar as it now is, and the score's record
// (waiting to be performed again).
type BarWritten struct {
	Bar   any    `json:"bar"`
	Score Record `json:"score"`
}

func checkStaves(staves []string) error {
	if len(staves) == 0 {
		return errors.New("staves is a list with one line of text for each staff of the bar")
	}
	return nil
}

func (s *Store) correctable(r *Record) bool {
	if ours(r, "corrected") != nil || !bars.Installed() {
		return false
	}
	st, err := os.Stat(filepath.Join(s.dir, r.ID, "score.musicxml"))
	return err == nil && st.Mode().IsRegular()
}

// read is the folder of a score whose bars can be corrected, and the score as read and corrected
// so far.
func (s *Store) read(id string) (folder, xml string, err error) {
	r, found := s.Get(id)
	if !found {
		return "", "", noSuch(id)
	}
	if err := ours(&r, "corrected"); err != nil {
		return "", "", err
	}
	folder = filepath.Join(s.dir, id)
	data, err := os.ReadFile(filepath.Join(folder, "score.musicxml"))
	if err != nil {
		return "", "", errors.New("there is no printed score for this one, only its performance")
	}
	return folder, string(data), nil
}

// printed is where the bar is on the page, nil when the reading doesn't say. A bar that has been
// corrected by hand is no longer doubted.
func (s *Store) printed(id, part, n string) (*Print, error) {
	rec, _ := s.Get(id)
	edited := false
	for _, e := range rec.Edited {
		edited = edited || e == [2]string{part, n}
	}
	reading, err := s.reading(id)
	if err != nil || reading == nil {
		return nil, err
	}
	for _, m := range reading.Measures {
		if box, _ := m.BBox.([]any); m.Part != part || number(m.Number) != n || len(box) == 0 {
			continue
		}
		p := &Print{Page: m.Page, BBox: m.BBox, Confidence: m.Confidence, Flags: []string{}}
		if edited {
			p.Confidence = 1
		} else {
			for _, f := range m.Flags {
				if text, isText := f.(string); isText {
					p.Flags = append(p.Flags, text)
				} else {
					p.Flags = append(p.Flags, fmt.Sprint(f))
				}
			}
		}
		p.Doubtful = p.Confidence < doubt
		return p, nil
	}
	return nil, nil
}

// Bar is one bar of one part, as text to retype: barpencil's answer (the staves, the meter, a
// one-bar score to engrave, what a rewrite would lose) and, under "print", where it is on the
// page it was read from (null when that isn't known). A refusal is a *bars.Error.
func (s *Store) Bar(id, part, n string) (map[string]any, error) {
	_, xml, err := s.read(id)
	if err != nil {
		return nil, err
	}
	bar, err := bars.Ask("measure", map[string]any{"musicxml": xml, "part": part, "n": n})
	if err != nil {
		return nil, err
	}
	if bar["print"], err = s.printed(id, part, n); err != nil {
		return nil, err
	}
	return bar, nil
}

// BarPreview is the bar as typed, engraved, without writing anything.
func (s *Store) BarPreview(id, part, n string, staves []string) (map[string]any, error) {
	_, xml, err := s.read(id)
	if err == nil {
		err = checkStaves(staves)
	}
	if err != nil {
		return nil, err
	}
	return bars.Ask("preview", map[string]any{"musicxml": xml, "part": part, "n": n, "staves": staves})
}

// BarWrite writes the bar as typed into the score and has it performed again. What Zeus first
// read is kept beside it (score.asread.musicxml).
func (s *Store) BarWrite(id, part, n string, staves []string) (BarWritten, error) {
	if err := checkStaves(staves); err != nil {
		return BarWritten{}, err
	}
	folder, xml, err := s.read(id)
	if err != nil {
		return BarWritten{}, err
	}
	now, err := bars.Ask("measure", map[string]any{"musicxml": xml, "part": part, "n": n})
	if err != nil {
		return BarWritten{}, err
	}
	loses, _ := now["loses"].([]any)
	for _, l := range loses {
		if lost, _ := l.(map[string]any); lost["what"] == "voice" {
			return BarWritten{}, errors.New("this bar has more than one voice on a staff; retyping it here would delete the others")
		}
	}
	made, err := bars.Ask("rewrite", map[string]any{"musicxml": xml, "part": part, "n": n, "staves": staves})
	if err != nil {
		return BarWritten{}, err
	}
	written, _ := made["musicxml"].(string)
	if strings.TrimSpace(written) == "" {
		return BarWritten{}, &bars.Fault{Message: "the bar editor returned no score"}
	}
	first := filepath.Join(folder, "score.asread.musicxml")
	if _, err := os.Stat(first); os.IsNotExist(err) {
		if err := pipeline.WriteAtomic(first, []byte(xml)); err != nil {
			return BarWritten{}, err
		}
	}
	if err := pipeline.WriteAtomic(filepath.Join(folder, "score.musicxml"), []byte(written)); err != nil {
		return BarWritten{}, err
	}
	s.mu.Lock()
	r := s.items[id]
	if r == nil { // removed while it was being written
		s.mu.Unlock()
		return BarWritten{}, noSuch(id)
	}
	seen := false
	for _, e := range r.Edited {
		seen = seen || e == [2]string{part, n}
	}
	if !seen {
		r.Edited = append(r.Edited, [2]string{part, n})
	}
	err = s.save()
	s.mu.Unlock()
	if err != nil {
		return BarWritten{}, err
	}
	score, err := s.Refresh(id, Ask{})
	if err != nil {
		return BarWritten{}, err
	}
	return BarWritten{Bar: made["bar"], Score: score}, nil
}

// --- converting -----------------------------------------------------------------------------

// next takes the oldest score waiting to be converted, or performed again.
func (s *Store) next() (Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var r *Record
	for _, c := range s.items {
		if (c.State == Queued || c.Refresh) && (r == nil || c.Added < r.Added || (c.Added == r.Added && c.ID < r.ID)) {
			r = c
		}
	}
	if r == nil {
		return Record{}, false
	}
	if !(r.Refresh && r.State == Ready) { // one performed again stays "ready" (and playable) meanwhile
		r.State = Converting
	} else {
		r.Again = true // and says it is in hand: nothing else would show that it is not finished
	}
	r.Refresh = false
	if err := s.save(); err != nil {
		log.Printf("scores: %v", err)
	}
	return clone(r), true
}

// short is the first letters of a message: what fits on the page.
func short(err error, most int) string {
	if r := []rune(err.Error()); len(r) > most {
		return string(r[:most])
	}
	return err.Error()
}

// perform converts one score and keeps what was made: perform.json and the sheet. rec is the
// store's copy of the record, which the pipeline writes its notes on.
func (s *Store) perform(rec *Record) (err error) {
	defer func() { // one bad score mustn't stop the queue
		if p := recover(); p != nil {
			err = fmt.Errorf("the pipeline broke: %v", p)
		}
	}()
	if s.convert == nil {
		return errors.New("there is no pipeline to convert it")
	}
	folder := filepath.Join(s.dir, rec.ID)
	rec.Job.By = rec.Composer // (who wrote it, for the playing of its ornaments: pipeline.WithComposer)
	made, err := s.convert(filepath.Join(folder, "input."+rec.Input), rec.Input, &rec.Job, folder)
	if err != nil {
		return err
	}
	if made.Perform == nil {
		return errors.New("the pipeline returned no performance")
	}
	events := music.Events(made.Perform)
	struck := false
	for _, e := range events {
		struck = struck || e.Kind == music.On
	}
	if !struck {
		return errors.New("the performance has no notes")
	}
	data, err := json.Marshal(made.Perform)
	if err != nil {
		return err
	}
	if err := pipeline.WriteAtomic(filepath.Join(folder, "perform.json"), data); err != nil {
		return err
	}
	// the copy the performance's note ids point into; score.musicxml stays the reading
	if err := pipeline.WriteAtomic(filepath.Join(folder, "sheet.musicxml"), []byte(made.MusicXML)); err != nil {
		return err
	}
	length := math.Round(music.Duration(events)*10) / 10
	rec.Sheet, rec.Hands = true, music.HandsOf(made.Perform)
	rec.Tempo, rec.WrittenTempo = made.Perform.TempoBpm, made.Perform.WrittenTempoBpm
	rec.Duration = &length
	return nil
}

// Step converts the oldest queued score. False if there was none.
func (s *Store) Step() bool {
	rec, found := s.next()
	if !found {
		return false
	}
	err := s.perform(&rec)
	if err != nil {
		log.Printf("scores: %s failed: %v", rec.ID, err)
	}
	s.mu.Lock()
	r := s.items[rec.ID]
	if r != nil { // (removed while it converted: forget it)
		// what the pipeline noted on the record: the parts it found (so they can be chosen from),
		// a job still running at Zeus (so a retry continues it), its warnings, what was performed.
		// What was asked for (style, tempo_scale) is not copied back: it may have been asked
		// again meanwhile.
		r.Warning, r.Warnings, r.Parts, r.PianoParts = rec.Warning, rec.Warnings, rec.Parts, rec.PianoParts
		r.OmrJob, r.PerformJob, r.Reading = rec.OmrJob, rec.PerformJob, rec.Reading
		r.PerformedAs, r.Revision = rec.PerformedAs, rec.Revision
		r.Sheet, r.Hands, r.Tempo, r.WrittenTempo = rec.Sheet, rec.Hands, rec.Tempo, rec.WrittenTempo
		s.nameFromThePage(r)
		r.Again = false
		done := s.now()
		switch {
		case err == nil:
			r.State, r.Error, r.Done, r.Duration = Ready, nil, &done, rec.Duration
		case rec.State == Ready: // performing again: the performance it has stays
			r.Warning = "couldn't fetch the latest performance: " + short(err, 200)
		default:
			why := short(err, 300)
			r.State, r.Error, r.Done = Failed, &why, &done
		}
		if serr := s.save(); serr != nil {
			log.Printf("scores: %v", serr)
		}
	}
	s.mu.Unlock()
	if r != nil && err == nil && s.OnChange != nil {
		s.OnChange()
	}
	return true
}

// Run converts whatever is queued, then waits to be woken by an import (or a minute), until ctx
// is done.
func (s *Store) Run(ctx context.Context) {
	for {
		for ctx.Err() == nil && s.Step() {
		}
		timer := time.NewTimer(Idle)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// dial is a dial's value as kept: to two places; nil stays nil.
func dial(v *float64) *float64 {
	if v == nil {
		return nil
	}
	r := math.Round(*v*100) / 100
	return &r
}
