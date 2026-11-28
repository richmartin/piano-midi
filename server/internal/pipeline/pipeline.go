// Package pipeline turns sheet music into a performance, through Zeus (the fleet's AI services; its
// music lives in Orpheus).
//
// The server asks Zeus itself: /ai/v1/omr reads a printed score (a PDF) into MusicXML, /ai/v1/perform
// turns MusicXML into a performance (every note with its time, loudness, printed bar and hand; the
// pedals; where every bar starts). MusicXML that came as MusicXML is never "read": it goes straight
// to perform. Nothing here runs a model, and nothing goes through another app.
//
// Zeus's contract (jobs.go, components/orpheus/server.py; pinned by this package's tests):
//
//	POST /ai/v1/omr       multipart file (PDF) + hint          -> 202 {job}
//	POST /ai/v1/perform   {musicxml, parts, style, tempoScale?} -> 202 {job}     (an unknown field is a 400)
//	GET  /ai/v1/<cap>/jobs/<job>   {state: queued|running|done|failed, error?, result?}; 404 job_not_found
//	omr result:      {musicxml, parts[], quality{measures, low}, ...}
//	perform result:  {notes[{startMs, endMs, pitch, velocity, part, measure, noteId, staff?,
//	                         scoreNoteId?, scoreTiedIds?}],
//	                  pedals[{atMs, cc, value}], barsMs[], measureMap[{index, measure}], tempoBpm,
//	                  writtenTempoBpm, durationMs, style, warnings[], model, revision, artefacts?{score}}
//	GET  /ai/v1/perform/jobs/<job>/score.musicxml   the score as sent, every <note> given an id; a
//	                  performed note's scoreNoteId is its printed note there (the page lights it).
//	                  Kept only minutes after the job: fetched the moment it is done.
//
// `style` in the result is the style produced, which may not be the one asked for.
// Every request says how urgent it is (X-Zeus-Priority): "deferred" here, for a score someone asked
// for and will come back to.
package pipeline

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"mime/multipart"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"piano/internal/music"
	"piano/internal/zeus"
)

// Accepts is the kinds of file the pipeline takes, best first: MusicXML needs no reading.
var Accepts = []string{"mxl", "musicxml", "xml", "pdf"}

// Styles Zeus performs in. Anything else asked for is performed as the first.
var Styles = []string{"musical", "literal"}

// How long things may take. Variables so a test can shrink them.
var (
	Poll        = 4 * time.Second  // between two looks at a job
	GiveUp      = 45 * time.Minute // a long scan through a busy GPU, at the very worst
	OutageWait  = 10 * time.Minute // Zeus restarting or deploying: wait this long
	MaxUnpacked = 20 * 1024 * 1024 // bytes of score a compressed file may hold
)

const (
	doubtful = 0.10   // share of low-confidence bars worth a warning
	seed     = 7      // the same score performs the same way twice
	ring     = 5000.0 // ms a last chord may ring past the last bar line
)

// Error is a score that can't be converted, in words for the person who imported it. (An outage
// that outlasted the wait comes back as Zeus's own *zeus.Outage, a refusal as *zeus.Refused.)
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

func errorf(format string, a ...any) error { return &Error{fmt.Sprintf(format, a...)} }

// Part is one part of a score as printed.
type Part struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Staves int    `json:"staves"`
}

// Reading is what a score's record says of how it was read from its pages.
type Reading struct {
	Measures any      `json:"measures,omitempty"` // bars read
	Low      any      `json:"low,omitempty"`      // of those, how many the reader doubted
	Pages    any      `json:"pages"`
	Notes    []string `json:"notes,omitempty"` // what the reader said of its own reading (a part may be missing, …)
	// Title and Composer are what the page itself says above the music, exactly as printed, when
	// it says (Zeus reads them; never guessed). They name a score nobody named when bringing it.
	Title    string `json:"title,omitempty"`
	Composer string `json:"composer,omitempty"`
	// Parts is how each part came out, when the reader says: the piano is judged on the parts
	// it plays, not on a solo line above them that was read less well.
	Parts []PartRead `json:"parts,omitempty"`
}

// PartRead is how well one part of a page was read.
type PartRead struct {
	ID       string  `json:"id"`
	Measures float64 `json:"measures"`
	Low      float64 `json:"low"`
}

// Layouts is what a printed page can be said to hold, and the hint Zeus's reader is given for
// each. The hint says what is true of the PAGE, not of what the piano will play: Zeus checks its
// reading against it, and "read as 1 part on 2 staves, but the page should have 2 parts on 3" is
// how a missing solo line is noticed. Not known: no hint at all.
var Layouts = map[string]string{"piano": "pianoform", "solo-with-piano": "solo-with-piano"}

// Job is the part of a score's record the pipeline reads and writes: Style, TempoScale and
// PianoParts as asked (PianoParts is filled in when the choice is clear); the parts found, the ids
// of jobs still running at Zeus (so a retry continues them rather than starting again), and what
// Zeus noted. The store keeps these under the same names in its records.
type Job struct {
	Style      string  `json:"style,omitempty"`
	TempoScale float64 `json:"tempo_scale,omitempty"`
	// Timing and Dynamics are how far a musical performance departs from the page: how far the
	// tempo bends and how far loudness is shaped, 0 (as written) to 3, 1 being Zeus's norm for the
	// music. Nil: not asked, and Zeus's norm.
	Timing      *float64 `json:"timing,omitempty"`
	Dynamics    *float64 `json:"dynamics,omitempty"`
	PianoParts  []string `json:"piano_parts,omitempty"`
	Parts       []Part   `json:"parts,omitempty"`
	OmrJob      string   `json:"omr_job,omitempty"`
	PerformJob  string   `json:"perform_job,omitempty"`
	Warning     string   `json:"warning,omitempty"`
	Warnings    []string `json:"warnings,omitempty"`
	Reading     *Reading `json:"reading,omitempty"`
	PerformedAs string   `json:"performed_as,omitempty"`
	Revision    string   `json:"revision,omitempty"`
	Layout      string   `json:"layout,omitempty"` // what the page holds, as the person said: a key of Layouts, or ""
	// By is the composer as the piano knows them (the record's own; not kept here). Zeus plays
	// ornaments by the practice of the composer's time and finds the composer in the score; a
	// score that doesn't name one (every reading from a printed page) is told.
	By string `json:"-"`
}

// Result is a converted score: the score the page draws, and Zeus's performance of it.
type Result struct {
	MusicXML string
	Perform  *music.Perform
}

// Measure is one bar of a reading: its box on its page and how sure the reader was.
type Measure struct {
	Part       string  `json:"part"`
	Number     any     `json:"number"` // as Zeus gives it: a number or text
	Page       any     `json:"page"`
	BBox       any     `json:"bbox"`
	Confidence float64 `json:"confidence"`
	Flags      []any   `json:"flags"`
}

// ReadingFile is reading.json, kept beside a score read from a PDF: what the bar editor needs.
type ReadingFile struct {
	Job      string    `json:"job"`
	Pages    any       `json:"pages"`
	PageDpi  any       `json:"pageDpi"`
	Kept     []int     `json:"kept"` // the pages whose images are in pages/<n>.png
	Measures []Measure `json:"measures"`
	Realised any       `json:"realised"`
	Warnings []string  `json:"warnings"`
}

// Pipeline asks one Zeus. Sleep and Clock are there to be replaced in tests.
type Pipeline struct {
	Zeus  *zeus.Client
	Sleep func(time.Duration)
	Clock func() time.Time
}

// New makes a pipeline that asks the given Zeus (nil: not configured; Convert then says so).
func New(client *zeus.Client) *Pipeline {
	return &Pipeline{Zeus: client, Sleep: time.Sleep, Clock: time.Now}
}

// Ready is true when Zeus's address and token are both set.
func (p *Pipeline) Ready() bool { return p.Zeus.Ready() }

// ask sends one request and reads the JSON object Zeus answers with.
func (p *Pipeline) ask(method, path string, body []byte, ctype string) (map[string]any, error) {
	_, got, err := p.Zeus.Do(method, path, body, ctype, zeus.Deferred)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	if len(got) > 0 {
		if err := json.Unmarshal(got, &out); err != nil {
			return nil, errorf("Zeus's reply made no sense: %v", err)
		}
	}
	return out, nil
}

// --- the score itself: ordinary parsing, no model -------------------------------------------

// Sniff says what a file is by its bytes rather than its name: "pdf", "mxl" (a zip), "xml", or "".
func Sniff(data []byte) string {
	head := data[:min(len(data), 512)]
	for len(head) > 0 && bytes.IndexByte([]byte("\xef\xbb\xbf \t\r\n"), head[0]) >= 0 {
		head = head[1:]
	}
	switch {
	case bytes.HasPrefix(head, []byte("%PDF-")):
		return "pdf"
	case bytes.HasPrefix(head, []byte("PK\x03\x04")):
		return "mxl"
	case bytes.HasPrefix(head, []byte("<?xml")), bytes.Contains(head, []byte("<score-partwise")),
		bytes.Contains(head, []byte("<score-timewise")):
		return "xml"
	}
	return ""
}

// decoder reads XML that is already text: whatever encoding its first line declares, the bytes in
// hand are UTF-8 (a file that wasn't has had its bad bytes replaced), so no conversion is wanted.
func decoder(text string) *xml.Decoder {
	d := xml.NewDecoder(strings.NewReader(text))
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	return d
}

// UnpackMXL opens a compressed MusicXML (.mxl): a zip, whose META-INF/container.xml names the
// score inside.
func UnpackMXL(data []byte) (string, error) {
	cant := func(err error) error { return errorf("that compressed score can't be opened: %v", err) }
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", cant(err)
	}
	files := map[string]*zip.File{}
	for _, f := range z.File {
		if files[f.Name] == nil {
			files[f.Name] = f
		}
	}
	root := ""
	if c := files["META-INF/container.xml"]; c != nil {
		text, err := unzip(c, MaxUnpacked)
		if err != nil {
			return "", cant(err)
		}
		if root, err = rootfile(string(text)); err != nil {
			return "", cant(err)
		}
	}
	if root == "" {
		for _, f := range z.File {
			low := strings.ToLower(f.Name)
			if (strings.HasSuffix(low, ".xml") || strings.HasSuffix(low, ".musicxml")) && !strings.HasPrefix(f.Name, "META-INF/") {
				root = f.Name
				break
			}
		}
	}
	if root == "" {
		return "", errorf("that compressed score has no score inside")
	}
	if files[root] == nil {
		return "", cant(fmt.Errorf("there is no %q in it", root))
	}
	text, err := unzip(files[root], MaxUnpacked+1) // (the zip's declared size isn't trusted)
	if err != nil {
		return "", cant(err)
	}
	if len(text) > MaxUnpacked {
		return "", errorf("that compressed score unpacks to something far too big")
	}
	return strings.ToValidUTF8(string(text), "�"), nil
}

func unzip(f *zip.File, limit int) ([]byte, error) {
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(io.LimitReader(r, int64(limit)))
}

// rootfile is the path the container names: the full-path of its first <rootfile>, "" if none.
func rootfile(container string) (string, error) {
	d := decoder(container)
	found := false
	path := ""
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		if el, ok := tok.(xml.StartElement); ok && el.Name.Local == "rootfile" && !found {
			found = true
			path = attr(el, "full-path")
		}
	}
}

func attr(el xml.StartElement, name string) string {
	for _, a := range el.Attr {
		if a.Name.Local == name && a.Name.Space == "" {
			return a.Value
		}
	}
	return ""
}

// PartsOf is the score's parts as printed. An *Error if it isn't a score.
func PartsOf(musicxml string) ([]Part, error) {
	// One pass, keeping for every open element the text before its first child (all that a part's
	// name or a staff number ever is).
	type open struct {
		name, id string
		text     strings.Builder
		child    bool
	}
	var (
		stack  []*open
		root   string
		order  []string // part ids, in the order the part list names them
		names  = map[string]string{}
		named  = map[*open]bool{} // a score-part whose name has been found (the first one counts)
		staves = map[string]int{} // the highest staff any <part> of that id mentions
	)
	d := decoder(musicxml)
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errorf("that isn't a score the piano can read: %v", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if len(stack) > 0 {
				stack[len(stack)-1].child = true
			} else if root == "" {
				root = t.Name.Local
			}
			el := &open{name: t.Name.Local, id: attr(t, "id")}
			if el.name == "score-part" {
				if _, seen := names[el.id]; !seen {
					order = append(order, el.id)
				}
				names[el.id] = ""
			}
			stack = append(stack, el)
		case xml.CharData:
			if len(stack) > 0 && !stack[len(stack)-1].child {
				stack[len(stack)-1].text.Write(t)
			}
		case xml.EndElement:
			el := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			text := strings.TrimSpace(el.text.String())
			switch el.name {
			case "part-name":
				if n := len(stack); n > 0 && stack[n-1].name == "score-part" && !named[stack[n-1]] {
					named[stack[n-1]] = true
					names[stack[n-1].id] = strings.Join(strings.Fields(text), " ")
				}
			case "staves", "staff":
				n, err := strconv.Atoi(text)
				if err != nil || strings.Trim(text, "0123456789") != "" {
					break
				}
				for _, up := range stack {
					if up.name == "part" {
						staves[up.id] = max(staves[up.id], n)
					}
				}
			}
		}
	}
	if root == "" {
		return nil, errorf("that isn't a score the piano can read: there is nothing in it")
	}
	if root != "score-partwise" && root != "score-timewise" {
		return nil, errorf("that isn't a score the piano can read (no MusicXML score in it)")
	}
	if len(order) == 0 {
		return nil, errorf("that score has no parts in it")
	}
	parts := make([]Part, 0, len(order))
	for _, id := range order {
		parts = append(parts, Part{ID: id, Name: names[id], Staves: max(1, staves[id])})
	}
	return parts, nil
}

// ChooseParts is what the piano plays when the choice is clear: the one two-staff part (solo
// piano, a song's accompaniment), both of two (four hands), or the only part there is. Nil: the
// person chooses.
func ChooseParts(parts []Part) []string {
	var two []string
	for _, p := range parts {
		if p.Staves >= 2 {
			two = append(two, p.ID)
		}
	}
	if len(two) == 1 || len(two) == 2 {
		return two
	}
	if len(parts) == 1 {
		return []string{parts[0].ID}
	}
	return nil
}

// num reads a number out of Zeus's JSON, or says there wasn't one.
func num(v any) (float64, bool) {
	f, ok := v.(float64)
	return f, ok
}

func numOr(m map[string]any, key string, missing float64) float64 {
	if f, ok := num(m[key]); ok {
		return f
	}
	return missing
}

// Checked is the performance (Zeus's result, as it came) with its clock made sure of, or an *Error:
// it isn't played at all. barsMs must rise and cover every performed bar the map names; durationMs
// is believed only when it agrees with the notes and the bar lines (the performer once sent twice
// the clock). Notes with no length are left out. The map given is not changed.
func Checked(perform map[string]any) (map[string]any, error) {
	var notes []any
	last := math.Inf(-1)
	all, _ := perform["notes"].([]any)
	for _, v := range all {
		n, _ := v.(map[string]any)
		if n != nil && numOr(n, "endMs", 0) > numOr(n, "startMs", -1) {
			notes = append(notes, n)
			last = max(last, numOr(n, "endMs", 0))
		}
	}
	if len(notes) == 0 {
		return nil, errorf("Zeus's performance has no notes in it")
	}
	var bars []float64
	raw, _ := perform["barsMs"].([]any)
	for _, v := range raw {
		b, ok := num(v)
		if !ok || (len(bars) > 0 && b <= bars[len(bars)-1]) {
			return nil, errorf("Zeus's performance doesn't keep time (its bar lines don't run forward)")
		}
		bars = append(bars, b)
	}
	if len(bars) < 2 {
		return nil, errorf("Zeus's performance doesn't keep time (its bar lines don't run forward)")
	}
	mm, _ := perform["measureMap"].([]any)
	for _, v := range mm {
		m, _ := v.(map[string]any)
		if i := int(numOr(m, "index", -1)); i < 0 || i >= len(bars)-1 {
			return nil, errorf("Zeus's performance names bars it has no time for")
		}
	}
	end := max(bars[len(bars)-1], last)
	said := numOr(perform, "durationMs", 0)
	if said < end || said > end+ring {
		said = end
	}
	out := make(map[string]any, len(perform))
	for k, v := range perform {
		out[k] = v
	}
	out["notes"], out["durationMs"] = notes, said
	return out, nil
}

// --- asking Zeus ---------------------------------------------------------------------------

// job runs a Zeus job to its result, remembering its id (*id, a field of the record) so a restart
// continues it. submit makes the body that starts one. It returns the result and the finished
// job's id, which its artefacts are asked for by.
func (p *Pipeline) job(cap string, id *string, submit func() (body []byte, ctype string, err error), end time.Time) (map[string]any, string, error) {
	var down time.Time // when Zeus was first out, this stretch
	for {
		d, err := func() (map[string]any, error) {
			if *id == "" {
				body, ctype, err := submit()
				if err != nil {
					return nil, err
				}
				sent, err := p.ask("POST", "/ai/v1/"+cap, body, ctype)
				if err != nil {
					return nil, err
				}
				started, _ := sent["job"].(string)
				if started == "" {
					return nil, errorf("Zeus didn't say which %s job it started", cap)
				}
				*id = started
			}
			return p.ask("GET", "/ai/v1/"+cap+"/jobs/"+*id, nil, "")
		}()
		var gone *zeus.JobGone
		var outage *zeus.Outage
		switch {
		case errors.As(err, &gone):
			*id = ""
			if p.Clock().After(end) { // (a Zeus that forgets every job at once is not asked for ever)
				return nil, "", errorf("Zeus took too long; try again later")
			}
			continue
		case errors.As(err, &outage):
			if down.IsZero() {
				down = p.Clock()
			}
			if p.Clock().Sub(down) > OutageWait || p.Clock().After(end) {
				return nil, "", err
			}
			p.Sleep(Poll)
			continue
		case err != nil:
			return nil, "", err
		}
		down = time.Time{}
		switch d["state"] {
		case "done":
			done := *id
			*id = ""
			result, ok := d["result"].(map[string]any)
			if !ok {
				return nil, "", errorf("Zeus finished the %s job with nothing in it", cap)
			}
			return result, done, nil
		case "failed":
			*id = ""
			if why := text(d["error"]); why != "" {
				return nil, "", &Error{why}
			}
			return nil, "", errorf("Zeus couldn't finish the %s job", cap)
		}
		if p.Clock().After(end) {
			return nil, "", errorf("Zeus took too long; try again later")
		}
		p.Sleep(Poll)
	}
}

// text is a value of Zeus's JSON as words: a string as it is, anything else as JSON writes it.
func text(v any) string {
	switch s := v.(type) {
	case nil:
		return ""
	case string:
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func texts(vs []any, most int) []string {
	out := []string{}
	for _, v := range vs[:min(len(vs), most)] {
		out = append(out, text(v))
	}
	return out
}

// WriteAtomic writes a file so that a crash leaves either the old version or the new one: a
// temporary file in the same folder, synced, renamed over the old, and the folder synced so the
// rename is on the disk too. (The store writes its files with this as well.)
func WriteAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(f.Name(), 0o644)
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
		return err
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// keepReading keeps what the bar editor needs of a reading beside the score (reading.json,
// pages/<n>.png): each bar's box on its page and how sure the reader was, and the pages
// themselves, which Zeus keeps only as long as the job's artefacts. A page that can't be fetched
// is done without.
func (p *Pipeline) keepReading(read map[string]any, job, workdir string) error {
	kept := []int{}
	if err := os.MkdirAll(filepath.Join(workdir, "pages"), 0o755); err != nil {
		return err
	}
	images, _ := read["pageImages"].([]any)
	for i, v := range images {
		n := i + 1
		path, _ := v.(string)
		png, err := func() ([]byte, error) {
			if !strings.HasPrefix(path, "/ai/v1/omr/jobs/") {
				return nil, errorf("not a page of the reading: %s", text(v))
			}
			_, png, err := p.Zeus.Do("GET", path, nil, "", zeus.Deferred)
			if err == nil && !bytes.HasPrefix(png, []byte("\x89PNG")) {
				err = errorf("not a PNG")
			}
			return png, err
		}()
		if err != nil {
			log.Printf("scores: page %d of the reading wasn't kept: %v", n, err)
			continue
		}
		if err := WriteAtomic(filepath.Join(workdir, "pages", strconv.Itoa(n)+".png"), png); err != nil {
			return err
		}
		kept = append(kept, n)
	}
	file := ReadingFile{Job: job, Pages: read["pages"], PageDpi: read["pageDpi"], Kept: kept, Measures: []Measure{},
		Realised: read["realised"]}
	if file.Realised == nil {
		file.Realised = []any{}
	}
	measures, _ := read["measures"].([]any)
	for _, v := range measures {
		if m, ok := v.(map[string]any); ok {
			flags, _ := m["flags"].([]any)
			file.Measures = append(file.Measures, Measure{Part: text(m["part"]), Number: m["number"], Page: m["page"],
				BBox: m["bbox"], Confidence: numOr(m, "confidence", 0), Flags: flags})
		}
	}
	warnings, _ := read["warnings"].([]any)
	file.Warnings = texts(warnings, 10)
	data, err := json.Marshal(file)
	if err != nil {
		return err
	}
	return WriteAtomic(filepath.Join(workdir, "reading.json"), data)
}

// musicxml is the score as MusicXML: the copy kept in workdir if a try before this one got that
// far, else the file itself, read by Zeus if it is a PDF.
func (p *Pipeline) musicxml(path, kind string, job *Job, workdir string, end time.Time) (string, error) {
	kept := filepath.Join(workdir, "score.musicxml")
	if data, err := os.ReadFile(kept); err == nil {
		return string(data), nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if is := Sniff(data); is != "" { // an .xml that is really a zip, a PDF named .mxl
		kind = is
	}
	var score string
	switch kind {
	case "pdf":
		read, id, err := p.job("omr", &job.OmrJob, func() ([]byte, string, error) {
			var body bytes.Buffer
			w := multipart.NewWriter(&body)
			var err error
			if hint := Layouts[job.Layout]; hint != "" {
				err = w.WriteField("hint", hint)
			}
			if err == nil {
				var f io.Writer
				if f, err = w.CreateFormFile("file", "score.pdf"); err == nil {
					_, err = f.Write(data)
				}
			}
			if err == nil {
				err = w.Close()
			}
			return body.Bytes(), w.FormDataContentType(), err
		}, end)
		if err != nil {
			return "", err
		}
		score, _ = read["musicxml"].(string)
		q, _ := read["quality"].(map[string]any)
		job.Warning = "" // decided once the parts the piano plays are known (below)
		job.Reading = &Reading{Measures: q["measures"], Low: q["low"], Pages: read["pages"], Notes: notesOf(read),
			Title: text(read["title"]), Composer: text(read["composer"]), Parts: partsRead(q)}
		if err := p.keepReading(read, id, workdir); err != nil {
			return "", err
		}
	case "mxl":
		if score, err = UnpackMXL(data); err != nil {
			return "", err
		}
	default:
		score = strings.ToValidUTF8(string(data), "�")
	}
	if _, err := PartsOf(score); err != nil { // a score at all? (before Zeus is asked to perform it)
		return "", err
	}
	return score, WriteAtomic(kept, []byte(score))
}

func has(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// Convert turns the score at path (a file of that kind) into the score the page draws and Zeus's
// performance of it. job is the score's record, read and written (see Job). workdir is the
// score's own folder: the reading is kept there, so a retry doesn't read the pages again.
func (p *Pipeline) Convert(path, kind string, job *Job, workdir string) (Result, error) {
	if !has(Accepts, kind) {
		return Result{}, errorf("the piano reads PDF and MusicXML, not .%s", kind)
	}
	if !p.Ready() {
		return Result{}, errorf("the piano can't reach Zeus yet (ZEUS_URL/ZEUS_TOKEN not set)")
	}
	end := p.Clock().Add(GiveUp)
	score, err := p.musicxml(path, kind, job, workdir, end)
	if err != nil {
		return Result{}, err
	}
	if job.Parts, err = PartsOf(score); err != nil {
		return Result{}, err
	}
	known, names := map[string]bool{}, []string{}
	for _, part := range job.Parts {
		known[part.ID] = true
		names = append(names, part.Name)
		if part.Name == "" {
			names[len(names)-1] = part.ID
		}
	}
	var chosen []string
	for _, id := range job.PianoParts { // what was asked for, where this score has it
		if known[id] {
			chosen = append(chosen, id)
		}
	}
	if len(chosen) == 0 {
		if chosen = ChooseParts(job.Parts); len(chosen) == 0 {
			return Result{}, errorf("which part should the piano play? This score has %s", strings.Join(names, ", "))
		}
	}
	job.PianoParts = chosen
	if doubted(job.Reading, chosen) {
		job.Warning = "doubtful reading: some bars may be wrong"
	} else if strings.HasPrefix(job.Warning, "doubtful reading") {
		job.Warning = ""
	}
	style := Styles[0]
	if has(Styles, job.Style) {
		style = job.Style
	}
	ask := map[string]any{"musicxml": WithComposer(score, job.By), "parts": chosen, "style": style, "seed": seed}
	if scale := job.TempoScale; scale != 0 && math.Abs(scale-1) > 1e-6 {
		ask["tempoScale"] = scale
	}
	if job.Timing != nil {
		ask["timing"] = *job.Timing
	}
	if job.Dynamics != nil {
		ask["dynamics"] = *job.Dynamics
	}
	raw, id, err := p.job("perform", &job.PerformJob, func() ([]byte, string, error) {
		body, err := json.Marshal(ask)
		return body, "application/json", err
	}, end)
	if err != nil {
		return Result{}, err
	}
	if raw, err = Checked(raw); err != nil {
		return Result{}, err
	}
	perform := &music.Perform{}
	if data, err := json.Marshal(raw); err != nil {
		return Result{}, err
	} else if err := json.Unmarshal(data, perform); err != nil {
		return Result{}, errorf("Zeus's performance made no sense: %v", err)
	}
	if name := perform.Artefacts["score"]; name != "" && id != "" {
		// the score with an id on every note, which the notes' scoreNoteId point into: the page
		// draws this one. It lives only minutes after the job; without it the bars still follow,
		// and the ids, which would point nowhere, are taken off the notes.
		marked, err := func() (string, error) {
			_, data, err := p.Zeus.Do("GET", "/ai/v1/perform/jobs/"+id+"/"+name, nil, "", zeus.Deferred)
			if err == nil && !utf8.Valid(data) {
				err = errorf("the marked score isn't text")
			}
			if err == nil {
				_, err = PartsOf(string(data))
			}
			return string(data), err
		}()
		if err == nil {
			score = marked
		} else {
			for i := range perform.Notes {
				perform.Notes[i].ScoreNoteID, perform.Notes[i].ScoreTiedIDs = "", nil
			}
		}
	}
	job.Warnings = texts(perform.Warnings, 10)
	job.PerformedAs = perform.Style
	if job.PerformedAs == "" {
		job.PerformedAs = style
	}
	job.Revision = perform.Revision
	return Result{MusicXML: score, Perform: perform}, nil
}

// notesOf is what Zeus's reader said of its own reading, for the person to see.
func notesOf(read map[string]any) []string {
	warnings, _ := read["warnings"].([]any)
	return texts(warnings, 10)
}

var (
	composerNamed = regexp.MustCompile(`<creator\b[^>]*\btype\s*=\s*["']composer["'][^>]*>\s*[^<\s]`)
	identOpen     = regexp.MustCompile(`<identification\b[^>]*>`)
	identBefore   = regexp.MustCompile(`<(?:defaults|credit|part-list)\b`) // identification comes before these
)

// WithComposer is the score naming its composer, when it doesn't already and the piano knows who
// it is (a reading from a printed page names nobody). Zeus chooses how to play trills and grace
// notes from the composer's time, and looks for the composer here; an unknown one is left out
// rather than guessed. A score that names its composer is returned as it is.
func WithComposer(score, name string) string {
	name = strings.TrimSpace(name)
	if name == "" || strings.EqualFold(name, "unknown composer") || composerNamed.MatchString(score) {
		return score
	}
	var esc strings.Builder
	_ = xml.EscapeText(&esc, []byte(name))
	creator := `<creator type="composer">` + esc.String() + `</creator>`
	if at := identOpen.FindStringIndex(score); at != nil {
		return score[:at[1]] + creator + score[at[1]:]
	}
	if at := identBefore.FindStringIndex(score); at != nil {
		return score[:at[0]] + "<identification>" + creator + "</identification>" + score[at[0]:]
	}
	return score
}

// partsRead is the reader's own account of each part (quality.parts[]), when it gives one.
func partsRead(q map[string]any) []PartRead {
	list, _ := q["parts"].([]any)
	var out []PartRead
	for _, v := range list {
		if m, ok := v.(map[string]any); ok && text(m["id"]) != "" {
			out = append(out, PartRead{ID: text(m["id"]), Measures: numOr(m, "measures", 0), Low: numOr(m, "low", 0)})
		}
	}
	return out
}

// doubted says whether enough of what the piano plays was read with little confidence to say so.
// Where the reader accounts for each part, only the parts the piano plays count: a violin line
// that was read poorly above a piano part that was read well is no doubt about the piano's notes.
func doubted(r *Reading, playing []string) bool {
	if r == nil {
		return false
	}
	bars, low := 0.0, 0.0
	for _, p := range r.Parts {
		if has(playing, p.ID) {
			bars, low = bars+p.Measures, low+p.Low
		}
	}
	if bars == 0 { // no account by part: the page as a whole
		bars, _ = num(r.Measures)
		low, _ = num(r.Low)
	}
	return bars != 0 && low/bars > doubtful
}
