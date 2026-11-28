// Package sources holds the online sheet-music sources the bookshelf browses and searches:
// public domain and open licences only. Each is a plugin (Source); package shelf makes one
// browsable catalogue of whatever the plugins can list.
//
//	openscore  OpenScore Lieder: ~1,300 songs for voice and piano as MusicXML (.mxl), CC0, on
//	           GitHub. MusicXML needs no reading from a page: the piano plays the accompaniment
//	           as engraved. Searched in a list of its files, fetched from GitHub once a day.
//	asap       ASAP: some 230 solo piano works (Bach to Prokofiev) as MusicXML, on GitHub.
//	mutopia    The Mutopia Project: engraved public-domain and CC scores, each with its LilyPond
//	           source, a PDF and a plain (mechanical) MIDI, all downloadable directly.
//	imslp      IMSLP: most of the classical piano repertoire as PDF scans. Searched here, but its
//	           file downloads sit behind a bot check (a CAPTCHA), which we don't get round: a
//	           result links to the IMSLP page, the person downloads the PDF and imports it.
//
// Every search returns items of one shape (Item). A source that is down or has changed its pages
// gives nothing and a warning in the log: the page shows what the others found.
package sources

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"piano/internal/catalogue"
)

// Item is one score a source has. The JSON names are the ones the page has always read.
//
// Group, Style and Era are left out of the JSON when empty, as the Python left them out for the
// sources that don't have them; everything else is always there.
type Item struct {
	Source        string            `json:"source"`          // the plugin's name
	Ref           string            `json:"ref"`             // the source's own id, unique within it
	Title         string            `json:"title"`           //
	Composer      string            `json:"composer"`        // as the source spells them
	ComposerDates Dates             `json:"composer_dates"`  // "1810–1849" when the source says
	Detail        string            `json:"detail"`          // opus, year, edition, or the set it is in
	Group         string            `json:"group,omitempty"` // a shelf within the composer, when the source has one
	Instrument    string            `json:"instrument"`      //
	Style         string            `json:"style,omitempty"` // Mutopia's own period: "Romantic"
	Licence       string            `json:"licence"`         //
	Formats       map[string]string `json:"formats"`         // mid | pdf | ly | mxl | musicxml -> url
	Page          string            `json:"page"`            // to open in a browser
	Auto          bool              `json:"auto"`            // true if it can be fetched without a person's help
	Era           string            `json:"era,omitempty"`   // baroque|classical|romantic|modern when the source says
}

// Dates is a composer's dates as a source gives them, or "" when it doesn't. It is null in the
// JSON then, as it always was.
type Dates string

// MarshalJSON writes no dates as null.
func (d Dates) MarshalJSON() ([]byte, error) {
	if d == "" {
		return []byte("null"), nil
	}
	return json.Marshal(string(d))
}

// Getter fetches a URL. Every source takes one, so a test never touches the network.
type Getter func(url string) ([]byte, error)

// Source is a place sheet music comes from. To add one: implement this and Register it. Every
// item it gives needs Source (its Name) and a Ref unique within it.
type Source interface {
	Name() string  // the id its items carry
	Title() string // as people know it
	About() string // one line: what it holds
	Home() string  // its web page
	// Exact: its scores come as MusicXML, played as engraved rather than read from a page.
	Exact() bool
	// Listed: it can say everything it has (Catalogue). False for a source that can only be
	// searched. The shelf has to know this without asking the source anything.
	Listed() bool
	Search(query string, get Getter) ([]Item, error)
	// Catalogue is everything this source has for the piano; nil from a source that is not
	// Listed. It may take minutes and many requests: it runs in the background, about weekly.
	Catalogue(get Getter) ([]Item, error)
}

// UserAgent says who is asking: the volunteers who run these sites should be able to tell.
const UserAgent = "pianod-score-browser/1 (a household piano; private use)"

// Timeout is how long one request may take.
const Timeout = 20 * time.Second

// maxBody stops a source that has gone wrong from filling memory. The largest thing fetched is
// GitHub's list of a repository's files, a few megabytes.
const maxBody = 64 << 20

var client = &http.Client{Timeout: Timeout}

// Get is the Getter used outside tests: a plain GET that says who is asking, gives up after
// Timeout, and treats anything but a 2xx as a failure.
func Get(rawURL string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, SafeURL(rawURL), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("%s answered %s", req.URL.Host, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("%s sent more than %d MB", req.URL.Host, maxBody>>20)
	}
	return body, nil
}

// quote percent-encodes every byte that is not a letter, a digit, one of "_.-~" or in safe:
// Python's urllib.parse.quote, which made the links already kept on disk.
func quote(s, safe string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			strings.IndexByte("_.-~", c) >= 0, strings.IndexByte(safe, c) >= 0:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

// SafeURL percent-encodes what isn't ASCII (OpenScore's paths have umlauts: "Ständchen"),
// leaving what is already encoded alone, so encoding twice changes nothing.
func SafeURL(u string) string {
	return quote(u, ":/?&=%#,+;@!$'()*[]~")
}

// param is one name and value of a query string.
type param struct{ k, v string }

// query builds a query string in the order given: the order the Python sent, so a request looks
// to the source as it always has.
func query(params ...param) string {
	parts := make([]string, len(params))
	for i, p := range params {
		parts[i] = url.QueryEscape(p.k) + "=" + url.QueryEscape(p.v)
	}
	return strings.Join(parts, "&")
}

// unquote undoes percent-encoding, leaving alone a "%" that isn't the start of one.
func unquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				out = append(out, byte(v))
				i += 2
				continue
			}
		}
		out = append(out, s[i])
	}
	return strings.ToValidUTF8(string(out), "�")
}

// utf8 is a page as text, whatever bytes a source sent.
func utf8(b []byte) string { return strings.ToValidUTF8(string(b), "�") }

var tag = regexp.MustCompile(`<[^>]+>`)

// text is the words of a piece of HTML: no tags, entities read, one space between words.
func text(fragment string) string {
	return strings.Join(strings.Fields(html.UnescapeString(tag.ReplaceAllString(fragment, " "))), " ")
}

// fold is how a title is matched against what somebody typed: no accents, no capitals.
func fold(s string) string { return strings.ToLower(catalogue.StripAccents(s)) }

// matches: every word typed is somewhere in the folded text.
func matches(folded string, words []string) bool {
	for _, w := range words {
		if !strings.Contains(folded, w) {
			return false
		}
	}
	return true
}

// first is at most n of items, never nil (the page wants [] for nothing found).
func first(items []Item, n int) []Item {
	if len(items) > n {
		items = items[:n]
	}
	return append([]Item{}, items...)
}

// gitTree reads GitHub's list of a repository's files into their paths.
func gitTree(raw []byte) ([]string, error) {
	var tree struct {
		Tree []struct {
			Path string `json:"path"`
		} `json:"tree"`
	}
	if err := json.Unmarshal(raw, &tree); err != nil {
		return nil, fmt.Errorf("GitHub's list of files could not be read: %w", err)
	}
	paths := make([]string, len(tree.Tree))
	for i, t := range tree.Tree {
		paths[i] = t.Path
	}
	return paths, nil
}

// treeTTL: a list of files fetched from GitHub is kept this long before it is asked for again.
const treeTTL = 24 * time.Hour

// info is the words every built-in source has about itself.
type info struct {
	name, title, about, home string
	exact                    bool
}

func (i info) Name() string  { return i.name }
func (i info) Title() string { return i.title }
func (i info) About() string { return i.about }
func (i info) Home() string  { return i.home }
func (i info) Exact() bool   { return i.exact }

// --- OpenScore Lieder ----------------------------------------------------------------------

const (
	openscoreTree      = "https://api.github.com/repos/OpenScore/Lieder/git/trees/main?recursive=1"
	openscoreRaw       = "https://raw.githubusercontent.com/OpenScore/Lieder/main/"
	openscorePage      = "https://github.com/OpenScore/Lieder/tree/main/"
	openscoreComposers = "https://raw.githubusercontent.com/OpenScore/Lieder/main/data/composers.yaml"
)

// song is an OpenScore item with the folded words it is found by.
type song struct {
	Item
	words string
}

var openscoreFile = regexp.MustCompile(`^scores/([^/]+)/([^/]+)/([^/]+)/(lc\d+)\.mxl$`)

// openscoreSongs: scores/<Family,_First>/<Set or _>/<Song>/lc123.mxl -> one song each.
func openscoreSongs(paths []string) []song {
	out := []song{}
	for _, path := range paths {
		m := openscoreFile.FindStringSubmatch(path)
		if m == nil {
			continue
		}
		for i := 1; i <= 4; i++ {
			m[i] = strings.TrimSpace(strings.ReplaceAll(unquote(m[i]), "_", " "))
		}
		comp, coll, title, lc := m[1], m[2], m[3], m[4]
		if fam, given, ok := strings.Cut(comp, ","); ok {
			comp = strings.TrimSpace(given) + " " + strings.TrimSpace(fam)
		}
		out = append(out, song{
			Item: Item{Source: "openscore", Ref: lc, Title: title, Composer: comp, Detail: coll, // "_" (no set) is "" by now
				Instrument: "Voice and piano", Licence: "CC0 (public domain)",
				Formats: map[string]string{"mxl": openscoreRaw + path},
				Page:    openscorePage + path[:strings.LastIndex(path, "/")], Auto: true},
			words: fold(comp + " " + coll + " " + title),
		})
	}
	return out
}

var (
	yamlHead  = regexp.MustCompile(`^\S.*:\s*$`)
	yamlField = regexp.MustCompile(`^\s+(name|born|died):\s*(.+?)\s*$`)
)

// OpenScoreDates reads OpenScore's data/composers.yaml (flat blocks of "  key: value") into
// folded composer name -> "1797–1828", or "b. 1990" for the living. It reads only the three
// lines it wants of each block, which is all the YAML there is to this file.
func OpenScoreDates(yaml string) map[string]string {
	out := map[string]string{}
	cur := map[string]string{}
	keep := func() {
		switch {
		case cur["name"] == "" || cur["born"] == "":
		case cur["died"] != "":
			out[fold(cur["name"])] = cur["born"] + "–" + cur["died"]
		default:
			out[fold(cur["name"])] = "b. " + cur["born"]
		}
	}
	for _, line := range strings.Split(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(yaml), "\n") {
		if yamlHead.MatchString(line) { // a new block starts at the margin
			keep()
			cur = map[string]string{}
		}
		if m := yamlField.FindStringSubmatch(line); m != nil {
			cur[m[1]] = strings.Trim(m[2], `'"`)
		}
	}
	keep()
	return out
}

// OpenScore is the OpenScore Lieder corpus.
type OpenScore struct {
	info
	now func() time.Time

	mu    sync.Mutex
	songs []song
	at    time.Time
}

// NewOpenScore is the OpenScore Lieder source, with nothing fetched yet.
func NewOpenScore() *OpenScore {
	return &OpenScore{now: time.Now, info: info{name: "openscore", title: "OpenScore Lieder",
		home: "https://github.com/OpenScore/Lieder", exact: true,
		about: "Some 1,300 songs for voice and piano, engraved by volunteers and given to the public domain"}}
}

func (o *OpenScore) Listed() bool { return true }

// Search looks in the list of the corpus's files, which is fetched at most once a day.
func (o *OpenScore) Search(q string, get Getter) ([]Item, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.songs) == 0 || o.now().Sub(o.at) > treeTTL {
		songs, err := o.fetch(get)
		if err != nil {
			return nil, err
		}
		o.songs, o.at = songs, o.now()
	}
	words := strings.Fields(fold(q))
	hits := []Item{}
	for _, s := range o.songs {
		if len(hits) < 40 && matches(s.words, words) {
			hits = append(hits, s.Item)
		}
	}
	return hits, nil
}

func (o *OpenScore) fetch(get Getter) ([]song, error) {
	raw, err := get(openscoreTree)
	if err != nil {
		return nil, err
	}
	paths, err := gitTree(raw)
	if err != nil {
		return nil, err
	}
	return openscoreSongs(paths), nil
}

// Catalogue is every song, each on the "Lieder and songs" shelf, with its composer's dates from
// the corpus's own list of composers when that can be had.
func (o *OpenScore) Catalogue(get Getter) ([]Item, error) {
	songs, err := o.fetch(get)
	if err != nil {
		return nil, err
	}
	dates := map[string]string{}
	if raw, err := get(openscoreComposers); err != nil {
		slog.Warn("openscore: no composer dates", "err", err)
	} else {
		dates = OpenScoreDates(utf8(raw))
	}
	out := make([]Item, len(songs))
	for i, s := range songs {
		out[i] = s.Item
		out[i].Group = "Lieder and songs"
		out[i].ComposerDates = Dates(dates[fold(s.Composer)])
	}
	return out, nil
}

// --- Mutopia ------------------------------------------------------------------------------

const mutopiaURL = "https://www.mutopiaproject.org/cgibin/make-table.cgi"

var (
	mutopiaTable = regexp.MustCompile(`(?s)<table class="table-bordered result-table">(.*?)</table>`)
	mutopiaCell  = regexp.MustCompile(`(?s)<td[^>]*>(.*?)</td>`)
	mutopiaFile  = regexp.MustCompile(`href="(https://www\.mutopiaproject\.org/ftp/[^"]+?\.(ly|mid|pdf|zip))"`)
	mutopiaA4    = regexp.MustCompile(`href="(https://www\.mutopiaproject\.org/ftp/[^"]+-a4\.pdf)"`)
	mutopiaInfo  = regexp.MustCompile(`piece-info\.cgi\?id=(\d+)`)
	leadingBy    = regexp.MustCompile(`^by\s+`)
	leadingFor   = regexp.MustCompile(`^for\s+`)
	lastBrackets = regexp.MustCompile(`\s*\(([^)]*)\)\s*$`)
)

// ParseMutopia reads a page of Mutopia's search results: one table to a piece, its facts in
// cells whose order is all that says what they are.
func ParseMutopia(page string) []Item {
	out := []Item{}
	for _, table := range mutopiaTable.FindAllStringSubmatch(page, -1) {
		var cells []string
		for _, c := range mutopiaCell.FindAllStringSubmatch(table[1], -1) {
			cells = append(cells, text(c[1]))
		}
		if len(cells) < 9 {
			continue
		}
		links := map[string]string{}
		for _, l := range mutopiaFile.FindAllStringSubmatch(table[1], -1) {
			links[l[2]] = l[1]
		}
		if a4 := mutopiaA4.FindStringSubmatch(table[1]); a4 != nil {
			links["pdf"] = a4[1] // of the paper sizes, the one that fits what the piano's reader expects
		}
		it := Item{Source: "mutopia", Ref: links["ly"], Title: cells[0], Page: mutopiaURL,
			Instrument: leadingFor.ReplaceAllString(cells[4], ""), Style: cells[6], Formats: map[string]string{}}
		if info := mutopiaInfo.FindStringSubmatch(table[1]); info != nil {
			it.Ref = info[1]
			it.Page = "https://www.mutopiaproject.org/cgibin/piece-info.cgi?id=" + info[1]
		}
		// the opus is a column of its own: "Nocturne" alone is one of twenty
		if cells[2] != "" && !strings.Contains(cells[0], cells[2]) {
			it.Title = cells[0] + ", " + cells[2]
		}
		composer := leadingBy.ReplaceAllString(cells[1], "")
		if dates := lastBrackets.FindStringSubmatch(composer); dates != nil {
			it.ComposerDates = Dates(dates[1])
		}
		it.Composer = strings.TrimSpace(lastBrackets.ReplaceAllString(composer, ""))
		var detail []string
		for _, c := range []string{cells[5], cells[8]} {
			if c != "" {
				detail = append(detail, c)
			}
		}
		it.Detail = strings.Join(detail, " · ")
		if len(cells) > 9 {
			it.Licence = cells[9]
		}
		for _, kind := range []string{"mid", "pdf", "ly"} {
			if u, ok := links[kind]; ok {
				it.Formats[kind] = u
			}
		}
		_, mid := links["mid"]
		_, ly := links["ly"]
		it.Auto = mid || ly
		out = append(out, it)
	}
	return out
}

// Mutopia is the Mutopia Project.
type Mutopia struct {
	info
	sleep func(time.Duration)
}

const (
	mutopiaPageSize = 10              // pieces to a page of its listing
	mutopiaMaxPages = 200             // where a listing that never ends is given up
	mutopiaPause    = 1 * time.Second // a volunteer project's server: one page a second
)

// NewMutopia is the Mutopia Project source.
func NewMutopia() *Mutopia {
	return &Mutopia{sleep: time.Sleep, info: info{name: "mutopia", title: "The Mutopia Project",
		home:  "https://www.mutopiaproject.org",
		about: "Public-domain editions typeset by volunteers; the piano reads them from the printed page"}}
}

func (m *Mutopia) Listed() bool { return true }

func (m *Mutopia) Search(q string, get Getter) ([]Item, error) {
	raw, err := get(mutopiaURL + "?" + query(param{"searchingfor", q}, param{"Instrument", "Piano"}))
	if err != nil {
		return nil, err
	}
	return ParseMutopia(utf8(raw)), nil
}

// Catalogue walks Mutopia's listing of piano pieces a page at a time and keeps what one piano
// can play: solo pieces and songs, not chamber music, and only what has a PDF to read.
func (m *Mutopia) Catalogue(get Getter) ([]Item, error) {
	out := []Item{}
	seen := map[string]bool{}
	for n := 0; n < mutopiaMaxPages; n++ {
		raw, err := get(mutopiaURL + "?" + query(param{"Instrument", "Piano"}, param{"startat", strconv.Itoa(n * mutopiaPageSize)}))
		if err != nil {
			return nil, err
		}
		found := ParseMutopia(utf8(raw))
		if len(found) == 0 {
			break
		}
		for _, it := range found {
			voice, others := false, false
			for _, w := range strings.Split(it.Instrument, ",") {
				switch strings.ToLower(strings.TrimSpace(w)) {
				case "piano":
				case "voice":
					voice = true
				default:
					others = true
				}
			}
			if _, pdf := it.Formats["pdf"]; seen[it.Ref] || others || !pdf {
				continue
			}
			seen[it.Ref] = true
			if voice {
				it.Group = "Lieder and songs"
			}
			switch style := strings.ToLower(it.Style); style {
			case "baroque", "classical", "romantic", "modern":
				it.Era = style
			}
			out = append(out, it)
		}
		m.sleep(mutopiaPause)
	}
	return out, nil
}

// --- IMSLP --------------------------------------------------------------------------------

const imslpURL = "https://imslp.org/api.php"

var imslpTitle = regexp.MustCompile(`^(.*) \(([^,()]+), ([^()]+)\)$`)

// ParseIMSLP reads IMSLP's search reply. A work's page is titled "Work (Family, First)";
// anything else found (a category, a person's page) is not a score and is left out.
func ParseIMSLP(raw []byte) ([]Item, error) {
	var data struct {
		Query struct {
			Search []struct {
				Title string `json:"title"`
			} `json:"search"`
		} `json:"query"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("IMSLP's reply could not be read: %w", err)
	}
	out := []Item{}
	for _, r := range data.Query.Search {
		m := imslpTitle.FindStringSubmatch(r.Title)
		if m == nil {
			continue
		}
		out = append(out, Item{
			Source: "imslp", Ref: r.Title, Title: m[1], Composer: strings.TrimSpace(m[3] + " " + m[2]),
			Detail:  "PDF scans; download on IMSLP, then import here",
			Licence: "public domain (check the edition)", Formats: map[string]string{},
			Page: "https://imslp.org/wiki/" + quote(strings.ReplaceAll(r.Title, " ", "_"), "/"),
		})
	}
	return out, nil
}

// IMSLP is the Petrucci library. It lets people download, not programs, so it can be searched
// and linked to but not listed.
type IMSLP struct{ info }

// NewIMSLP is the IMSLP source.
func NewIMSLP() *IMSLP {
	return &IMSLP{info{name: "imslp", title: "IMSLP", home: "https://imslp.org",
		about: "Nearly everything, as scans; it lets people download, not programs, so it is searched and linked"}}
}

func (*IMSLP) Listed() bool { return false }

func (*IMSLP) Search(q string, get Getter) ([]Item, error) {
	raw, err := get(imslpURL + "?" + query(param{"action", "query"}, param{"list", "search"}, param{"srsearch", q},
		param{"srnamespace", "0"}, param{"srlimit", "20"}, param{"format", "json"}))
	if err != nil {
		return nil, err
	}
	return ParseIMSLP(raw)
}

// Catalogue is nothing: IMSLP cannot be listed.
func (*IMSLP) Catalogue(Getter) ([]Item, error) { return nil, nil }

// --- ASAP ---------------------------------------------------------------------------------

const (
	asapTree = "https://api.github.com/repos/fosfrancesco/asap-dataset/git/trees/master?recursive=1"
	asapRaw  = "https://raw.githubusercontent.com/fosfrancesco/asap-dataset/master/"
	asapPage = "https://github.com/fosfrancesco/asap-dataset/tree/master/"
)

var (
	roman       = []string{"", "I", "II", "III", "IV", "V", "VI", "VII", "VIII"}
	opus        = regexp.MustCompile(`(?i)\bop[._ ]*(\d)`)
	bwv         = regexp.MustCompile(`(?i)\bbwv\b`)
	noRepeat    = regexp.MustCompile(`(?i)\bno (repeat|first repeat)\b`)
	plural      = regexp.MustCompile(`(?i)(sonatas|ballades|etudes|polonaises|scherzos|preludes|rhapsodies|impromptus)\b`)
	finalS      = regexp.MustCompile(`s\b`)
	numMovement = regexp.MustCompile(`^(\d+)-(\d+)(.*)$`)
	bwvNumber   = regexp.MustCompile(`^BWV \d+`)
	number      = regexp.MustCompile(`^(\d+)(.*)$`)
)

// words is a folder name as words: "Etudes_op_10" is "Etudes Op. 10", "bwv_846" is "BWV 846".
func words(s string) string {
	s = opus.ReplaceAllString(strings.ReplaceAll(s, "_", " "), "Op. $1")
	s = bwv.ReplaceAllString(s, "BWV")
	s = noRepeat.ReplaceAllString(s, "(no $1)")
	return strings.Join(strings.Fields(s), " ")
}

// singular is a set's name as one of its pieces: "Piano Sonatas" is "Piano Sonata". Only for the
// kinds of piece listed; "Images" stays "Images".
func singular(group string) string {
	if !plural.MatchString(group) {
		return group
	}
	if at := finalS.FindStringIndex(group); at != nil {
		return group[:at[0]] + group[at[1]:]
	}
	return group
}

// AsapTitle turns ASAP's folders ("Piano_Sonatas/28-2", "Fugue/bwv_846", "Etudes_op_10/12")
// into titles ("Piano Sonata No. 28: II", "Fugue, BWV 846", "Etude Op. 10 No. 12").
func AsapTitle(group, leaf string) string {
	g, l := words(group), words(leaf)
	one := strings.ReplaceAll(singular(g), "Rhapsodie", "Rhapsody")
	if m := numMovement.FindStringSubmatch(l); m != nil {
		movement := m[2]
		if n, err := strconv.Atoi(m[2]); err == nil && n < len(roman) {
			movement = roman[n]
		}
		return one + " No. " + m[1] + ": " + movement + m[3]
	}
	if bwvNumber.MatchString(l) {
		return g + ", " + l
	}
	if m := number.FindStringSubmatch(l); m != nil && (strings.TrimSpace(m[2]) == "" || strings.HasPrefix(m[2], " (")) {
		return one + " No. " + m[1] + m[2]
	}
	return g + ": " + l
}

// AsapScores reads ASAP's files: <Composer>/[<Set>/]<Piece>/xml_score.musicxml is one score
// (solo piano, MusicXML).
func AsapScores(paths []string) []Item {
	out := []Item{}
	for _, path := range paths {
		parts := strings.Split(path, "/")
		if parts[len(parts)-1] != "xml_score.musicxml" || (len(parts) != 3 && len(parts) != 4) {
			continue
		}
		leaf, folder := parts[len(parts)-2], path[:strings.LastIndex(path, "/")]
		it := Item{Source: "asap", Ref: folder, Composer: strings.ReplaceAll(parts[0], "_", " "), Title: words(leaf),
			Instrument: "Piano", Licence: "CC BY-NC-SA 4.0 (ASAP dataset)",
			Formats: map[string]string{"musicxml": asapRaw + path}, Page: asapPage + folder, Auto: true}
		if len(parts) == 4 {
			// its set heads the works on the shelf; the shelf itself is the kind of piece
			it.Title, it.Detail = AsapTitle(parts[1], leaf), words(parts[1])
		}
		out = append(out, it)
	}
	return out
}

// Asap is the ASAP dataset of piano scores.
type Asap struct {
	info
	now func() time.Time

	mu     sync.Mutex
	scores []Item
	at     time.Time
}

// NewAsap is the ASAP source, with nothing fetched yet.
func NewAsap() *Asap {
	return &Asap{now: time.Now, info: info{name: "asap", title: "ASAP piano scores",
		home: "https://github.com/fosfrancesco/asap-dataset", exact: true,
		about: "Some 230 solo piano works from Bach to Prokofiev, as engraved scores"}}
}

func (a *Asap) Listed() bool { return true }

// all is every score, from the list of files kept for a day.
func (a *Asap) all(get Getter) ([]Item, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.scores) == 0 || a.now().Sub(a.at) > treeTTL {
		raw, err := get(asapTree)
		if err != nil {
			return nil, err
		}
		paths, err := gitTree(raw)
		if err != nil {
			return nil, err
		}
		a.scores, a.at = AsapScores(paths), a.now()
	}
	return append([]Item{}, a.scores...), nil
}

func (a *Asap) Search(q string, get Getter) ([]Item, error) {
	all, err := a.all(get)
	if err != nil {
		return nil, err
	}
	typed := strings.Fields(fold(q))
	hits := []Item{}
	for _, s := range all {
		if matches(fold(s.Composer+" "+s.Title), typed) {
			hits = append(hits, s)
		}
	}
	return first(hits, 40), nil
}

func (a *Asap) Catalogue(get Getter) ([]Item, error) { return a.all(get) }

// --- the plugins ----------------------------------------------------------------------------

var (
	registryMu sync.RWMutex
	registry   []Source // in the order registered: the order they are searched and shown
)

// Register adds a source, or replaces the one of the same name where it stands.
func Register(s Source) error {
	if s == nil || s.Name() == "" {
		return errors.New("a source needs a name")
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	for i, old := range registry {
		if old.Name() == s.Name() {
			registry[i] = s
			return nil
		}
	}
	registry = append(registry, s)
	return nil
}

// Plugins is every registered source, in the order registered.
func Plugins() []Source {
	registryMu.RLock()
	defer registryMu.RUnlock()
	return append([]Source{}, registry...)
}

// Plugin is the registered source of that name.
func Plugin(name string) (Source, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	for _, s := range registry {
		if s.Name() == name {
			return s, true
		}
	}
	return nil, false
}

func init() {
	for _, s := range []Source{NewOpenScore(), NewAsap(), NewMutopia(), NewIMSLP()} {
		if err := Register(s); err != nil {
			panic(err) // each has a name: this cannot happen
		}
	}
}

// Search asks each registered source (or only those named; a name nobody registered is passed
// over with a warning) and puts what plays without help first. One source being down must not
// empty the page: its failure is logged and the others' results stand. No query, no results.
func Search(q string, only []string, get Getter) []Item {
	return searchIn(Plugins(), q, only, get)
}

func searchIn(plugins []Source, q string, only []string, get Getter) []Item {
	out := []Item{}
	q = strings.Join(strings.Fields(q), " ")
	if r := []rune(q); len(r) > 120 {
		q = string(r[:120])
	}
	if q == "" {
		return out
	}
	if get == nil {
		get = Get
	}
	asked := plugins
	if len(only) > 0 {
		asked = nil
		for _, name := range only {
			found := false
			for _, p := range plugins {
				if p.Name() == name {
					asked, found = append(asked, p), true
				}
			}
			if !found {
				slog.Warn("score search: no such source", "source", name)
			}
		}
	}
	for _, p := range asked {
		found, err := p.Search(q, get)
		if err != nil {
			slog.Warn("score search", "source", p.Name(), "err", err)
			continue
		}
		out = append(out, found...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Auto && !out[j].Auto })
	return out
}
