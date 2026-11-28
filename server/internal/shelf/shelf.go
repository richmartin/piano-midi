// Package shelf is the bookshelf: one browsable catalogue of the sheet music the sources hold
// (package sources' plugins).
//
// Browsing is by period, then composer, then a shelf within the composer (a genre or a set),
// then the works: Romantic > Franz Schubert > Lieder and songs. The catalogue is gathered from
// every plugin that can list what it has, in the background about once a week, and kept on disk
// (scores/shelf.json), so browsing never waits on the network and works when a source is down.
// A source that fails keeps the list it gave last time.
//
// A catalogue item is a source's item with these added or settled: "era", "composer" (as the
// library spells it), "composer_raw" (as the source did), "composer_slug", "dates", "group" and
// "exact" (it comes as MusicXML, so it is played as engraved rather than read from a page).
package shelf

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"piano/internal/catalogue"
	"piano/internal/sources"
)

// refreshEvery: a source's list older than this is asked for again.
const refreshEvery = 7 * 24 * time.Hour

// Other is the shelf for a title that names no kind of piece.
const Other = "Other pieces"

// eras are the periods, in the order the page shows them.
var eras = []struct{ slug, name, span string }{
	{"baroque", "Baroque", "1600–1750"}, {"classical", "Classical", "1750–1820"},
	{"romantic", "Romantic", "1820–1910"}, {"modern", "Modern", "1900 –"}, {"other", "Other", "undated"},
}

// genres: a title's kind, in the order tried. The first word found names the shelf, so
// "sonatina" has to come before "sonata".
var genres = []struct{ key, shelf string }{
	{"sonatina", "Sonatinas"}, {"sonata", "Sonatas"}, {"nocturne", "Nocturnes"}, {"prelude", "Preludes"},
	{"praeludium", "Preludes"}, {"fugue", "Fugues"}, {"fuga", "Fugues"}, {"invention", "Inventions"},
	{"mazurka", "Mazurkas"}, {"polonaise", "Polonaises"}, {"waltz", "Waltzes"}, {"valse", "Waltzes"},
	{"walzer", "Waltzes"}, {"etude", "Études"}, {"study", "Études"}, {"studies", "Études"},
	{"impromptu", "Impromptus"}, {"ballade", "Ballades"}, {"scherzo", "Scherzos"}, {"variation", "Variations"},
	{"rhapsod", "Rhapsodies"}, {"fantasi", "Fantasias"}, {"fantasy", "Fantasias"}, {"toccata", "Toccatas"},
	{"partita", "Suites and partitas"}, {"suite", "Suites and partitas"}, {"minuet", "Dances"},
	{"menuet", "Dances"}, {"gavotte", "Dances"}, {"gigue", "Dances"}, {"sarabande", "Dances"},
	{"dance", "Dances"}, {"tanz", "Dances"}, {"polka", "Dances"}, {"tango", "Dances"}, {"rondo", "Rondos"},
	{"bagatelle", "Bagatelles"}, {"intermezz", "Intermezzi"}, {"barcarol", "Barcarolles"},
	{"berceuse", "Berceuses"}, {"rag", "Rags"}, {"march", "Marches"}, {"song", "Lieder and songs"},
	{"lied", "Lieder and songs"},
}

// Item is a source's item, filed.
type Item struct {
	sources.Item
	ComposerRaw  string `json:"composer_raw"`  // what the source said, so a kept list can be filed again when the names here improve
	ComposerSlug string `json:"composer_slug"` //
	Dates        string `json:"dates"`         // the composer's, "1810–1849", or ""
	Exact        bool   `json:"exact"`         // MusicXML: played as engraved, not read from a page
}

var (
	notSlug  = regexp.MustCompile(`[^a-z0-9]+`)
	letters  = regexp.MustCompile(`[a-z]+`)
	year     = regexp.MustCompile(`\b(1[4-9]\d\d|20\d\d)\b`)
	byInits  = regexp.MustCompile(`^((?:\p{L}\.[\s-]*)+)(\S.*)$`)
	letter   = regexp.MustCompile(`\p{L}`)
	hyphen   = regexp.MustCompile(`\s*-\s*`)
	digit    = regexp.MustCompile(`\d`)
	digits   = regexp.MustCompile(`\d+`)
	suffixes = map[string]bool{"ii": true, "iii": true, "jr": true, "sr": true}

	peopleByKey   = map[string]person{}
	spellingByKey = map[string]string{}
)

func init() {
	for _, x := range people {
		peopleByKey[catalogue.Key(x.name)] = x
	}
	for from, to := range spellings {
		spellingByKey[catalogue.Key(from)] = to
	}
}

// slug is a name as it goes in a link: "Lieder and songs" is "lieder-and-songs".
func slug(s string) string {
	if out := strings.Trim(notSlug.ReplaceAllString(strings.ToLower(catalogue.AsciiFold(s)), "-"), "-"); out != "" {
		return out
	}
	return "unknown"
}

// genreOf is the shelf a title belongs on, by the kind of piece it names. A short key ("rag",
// "fuga") must be the whole word, give or take a plural, or "Bragging" would be a rag; a longer
// one need only start it ("fantasi" for Fantasia and Fantasie).
func genreOf(title string) string {
	words := letters.FindAllString(strings.ToLower(catalogue.AsciiFold(title)), -1)
	for _, g := range genres {
		for _, w := range words {
			if len(g.key) > 3 && strings.HasPrefix(w, g.key) || len(g.key) <= 3 && (w == g.key || w == g.key+"s") {
				return g.shelf
			}
		}
	}
	return Other
}

// eraOf is the period of a composer born that year (0: not known).
func eraOf(born int) string {
	switch {
	case born == 0:
		return "other"
	case born < 1730:
		return "baroque"
	case born < 1790:
		return "classical"
	case born < 1870:
		return "romantic"
	}
	return "modern"
}

// bornOf is the first year in a source's dates ("1810–1849", "b. 1990"), or 0.
func bornOf(dates string) int {
	n, _ := strconv.Atoi(year.FindString(dates))
	return n
}

// familyKey is the family name's key: the last word that isn't "II" or "Jr.".
func familyKey(name string) string {
	words := strings.Fields(name)
	last := ""
	for _, w := range words {
		if !suffixes[catalogue.Key(w)] {
			last = w
		}
	}
	if last == "" && len(words) > 0 {
		last = words[len(words)-1]
	}
	return catalogue.Key(last)
}

// initials: "C. Czerny" is "C", "J. F. F. Burgmüller" is "JFF"; "" for a name that is spelt out.
func initials(name string) string {
	m := byInits.FindStringSubmatch(strings.TrimSpace(name))
	if m == nil {
		return ""
	}
	return strings.ToUpper(strings.Join(letter.FindAllString(m[1], -1), ""))
}

// firstLetter is the first character of a name once folded to ASCII, or "".
func firstLetter(s string) string {
	if s = catalogue.AsciiFold(s); s != "" {
		return s[:1]
	}
	return ""
}

// fits: could the initials spelling name be the person spelt out as full? Family name and first
// letter agree, and so do the birth years where both are known.
func fits(name string, born int, full string, fullBorn int) bool {
	inits := initials(name)
	if inits == "" || initials(full) != "" || familyKey(name) != familyKey(full) {
		return false
	}
	if strings.ToUpper(firstLetter(strings.TrimSpace(full))) != firstLetter(inits) {
		return false
	}
	return !(born != 0 && fullBorn != 0 && born != fullBorn)
}

// one is the place in candidates of the only person the initials could be, or -1: two who fit
// are as good as none.
func one(name string, born int, candidates []person) int {
	hit := -1
	for i, c := range candidates {
		if fits(name, born, c.name, c.born) {
			if hit >= 0 {
				return -1
			}
			hit = i
		}
	}
	return hit
}

// showDates is a composer's dates for the page: the known years, else the source's own with its
// hyphen tidied, else nothing (a source's "?–?" isn't dates).
func showDates(born, died int, given string) string {
	if born != 0 && died != 0 {
		return fmt.Sprintf("%d–%d", born, died)
	}
	given = hyphen.ReplaceAllString(strings.TrimSpace(given), "–")
	if digit.MatchString(given) {
		return given
	}
	return ""
}

// registered: is that source, as registered with package sources, one that gives MusicXML?
func registered(source string) bool {
	p, ok := sources.Plugin(source)
	return ok && p.Exact()
}

// Place files a source's item: its composer under one name however the source spells them, its
// period and its shelf. What the source said is kept as ComposerRaw.
func Place(item sources.Item) Item {
	return place(Item{Item: item}, registered)
}

// place files an item, or files again one filed before (its ComposerRaw is then where to start).
func place(item Item, exact func(source string) bool) Item {
	raw := item.ComposerRaw
	if raw == "" {
		raw = item.Composer
	}
	if raw == "" {
		raw = "Unknown composer"
	}
	raw = strings.Join(strings.Fields(raw), " ")
	spelt := raw
	if to, ok := spellingByKey[catalogue.Key(raw)]; ok {
		spelt = to
	}
	givenBorn := bornOf(string(item.ComposerDates))

	// somebody listed here is never one of the library's composers: Clara Schumann is not Robert
	listed, isListed := peopleByKey[catalogue.Key(spelt)]
	var known catalogue.Composer
	found := false
	if !isListed {
		if known, found = catalogue.Find(spelt); !found {
			known, found = catalogue.FindByInitials(spelt) // Mutopia's "F. F. Chopin"
		}
	}
	who, era := person{name: spelt, born: givenBorn}, ""
	if found && known.Slug != catalogue.Unknown {
		who, era = person{known.Name, known.Born, known.Died}, known.Era
		item.ComposerSlug = known.Slug
	} else {
		if isListed {
			who = listed
		} else if i := one(spelt, givenBorn, people); i >= 0 {
			who = people[i]
		}
		item.ComposerSlug = slug(who.name)
	}
	// a composer has one shelf: what the library knows, else their birth year, else the source's word
	switch {
	case era != "":
	case who.born != 0:
		era = eraOf(who.born)
	case item.Era != "":
		era = item.Era
	default:
		era = "other"
	}
	item.Composer, item.ComposerRaw, item.Era = who.name, raw, era
	item.Dates = showDates(who.born, who.died, string(item.ComposerDates))
	if item.Group == "" {
		item.Group = genreOf(item.Title)
	}
	if item.Formats == nil {
		item.Formats = map[string]string{} // {} for the page, never null
	}
	item.Exact = exact(item.Source)
	return item
}

// Merge works across the sources: a composer one source gives by initials joins the same person
// another spells out ("S. Joplin" and "Scott Joplin"), when exactly one fits. The list handed in
// is left as it was.
func Merge(items []Item) []Item {
	var full []person // each composer spelt out, once
	var from []Item   // the item that spelling came from
	at := map[string]int{}
	for _, i := range items {
		if initials(i.Composer) != "" {
			continue
		}
		born := bornOf(i.Dates)
		if n, ok := at[i.ComposerSlug]; !ok {
			at[i.ComposerSlug] = len(full)
			full, from = append(full, person{name: i.Composer, born: born}), append(from, i)
		} else if full[n].born == 0 && born != 0 { // the first to say when they were born
			full[n], from[n] = person{name: i.Composer, born: born}, i
		}
	}
	out := make([]Item, len(items))
	for n, i := range items {
		if initials(i.Composer) != "" {
			if hit := one(i.Composer, bornOf(i.Dates), full); hit >= 0 {
				as := from[hit]
				i.Composer, i.ComposerSlug, i.Era = as.Composer, as.ComposerSlug, as.Era
				if as.Dates != "" {
					i.Dates = as.Dates
				}
			}
		}
		out[n] = i
	}
	return out
}

// SourceStatus is how a source's last gathering went. Error is why the last try failed (the
// list it gave before is kept), or nil; Tried is when that failing try was. Times are seconds
// since 1970, as pianod wrote them.
type SourceStatus struct {
	At    float64 `json:"at"`
	Count int     `json:"count"`
	Error *string `json:"error"`
	Tried float64 `json:"tried,omitempty"`
}

// SourceInfo is a plugin, for the page: what it is, and (once it has been asked) how much it
// gave and when. A source never asked has no at, count or error at all.
type SourceInfo struct {
	Name   string `json:"name"`
	Title  string `json:"title"`
	About  string `json:"about"`
	Home   string `json:"home"`
	Exact  bool   `json:"exact"`
	Listed bool   `json:"listed"`
	*SourceStatus
}

// Status is the plugins and whether a gathering is under way.
type Status struct {
	Busy    bool         `json:"busy"`
	Sources []SourceInfo `json:"sources"`
}

// Crumb is one step of the path browsed to. Sub is the composer's dates, on the composer's step.
type Crumb struct {
	Slug string  `json:"slug"`
	Name string  `json:"name"`
	Sub  *string `json:"sub,omitempty"`
}

// Node is something to browse into: a period, a composer, a shelf. Composers is only on a period.
type Node struct {
	Slug      string `json:"slug"`
	Name      string `json:"name"`
	Sub       string `json:"sub"`
	Count     int    `json:"count"`
	Composers int    `json:"composers,omitempty"`
}

// Result is what Browse answers. Total (everything on the shelves) is only given at the top.
type Result struct {
	Path  []Crumb `json:"path"`
	Nodes []Node  `json:"nodes"`
	Items []Item  `json:"items"`
	Total *int    `json:"total,omitempty"`
}

// kept is scores/shelf.json.
type kept struct {
	Items   []Item                  `json:"items"`
	Sources map[string]SourceStatus `json:"sources"`
}

// Shelf is the catalogue and where it is kept. Safe for use from many goroutines.
type Shelf struct {
	path    string
	plugins []sources.Source
	now     func() time.Time
	get     sources.Getter

	mu     sync.Mutex
	busy   bool
	items  []Item
	status map[string]SourceStatus
}

// New opens the shelf kept under dir (in scores/shelf.json), or an empty one. plugins are the
// sources to gather from, in the order the page shows them (sources.Plugins() outside tests);
// now is the clock (nil: time.Now).
//
// What was kept is filed again on every start: the names improve without asking the sources
// again. A file that can't be read is set aside as shelf.json.corrupt and the shelf starts
// empty, to be gathered afresh.
func New(dir string, plugins []sources.Source, now func() time.Time) (*Shelf, error) {
	if now == nil {
		now = time.Now
	}
	s := &Shelf{path: filepath.Join(dir, "scores", "shelf.json"), plugins: plugins, now: now, get: sources.Get,
		status: map[string]SourceStatus{}}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return nil, fmt.Errorf("the bookshelf has nowhere to be kept: %w", err)
	}
	var data kept
	raw, err := os.ReadFile(s.path)
	if err == nil {
		err = json.Unmarshal(raw, &data)
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		slog.Warn("bookshelf: shelf.json can't be read; set aside and starting empty", "err", err)
		_ = os.Rename(s.path, s.path+".corrupt") // kept for a post-mortem if it can be; either way we carry on
		data = kept{}
	}
	placed := make([]Item, len(data.Items))
	for i, it := range data.Items {
		placed[i] = place(it, s.exact)
	}
	s.items = Merge(placed)
	if data.Sources != nil {
		s.status = data.Sources
	}
	return s, nil
}

// exact: does that source give MusicXML? This shelf's own plugins say; for a source it no longer
// has (items kept from before), whatever is registered under the name.
func (s *Shelf) exact(source string) bool {
	for _, p := range s.plugins {
		if p.Name() == source {
			return p.Exact()
		}
	}
	return registered(source)
}

func seconds(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

// --- gathering ----------------------------------------------------------------------------

// Stale: is any source that can list itself due to be asked again (or never asked)?
func (s *Shelf) Stale() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := seconds(s.now())
	for _, p := range s.plugins {
		if p.Listed() && now-s.status[p.Name()].At > refreshEvery.Seconds() {
			return true
		}
	}
	return false
}

// Refresh asks every source that can list itself (or only the one named) for what it has, and
// keeps the result. A source that fails keeps what it gave before, and says why in its status:
// that is not an error here. While a gathering is under way a second call changes nothing and
// answers at once with Busy set.
//
// The error is for the caller's mistake (no such source, or one that can't be listed) or for a
// shelf that could not be written to disk.
func (s *Shelf) Refresh(only string) (Status, error) {
	if only != "" {
		if err := s.listable(only); err != nil {
			return s.Sources(), err
		}
	}
	s.mu.Lock()
	if s.busy {
		s.mu.Unlock()
		return s.Sources(), nil
	}
	s.busy = true
	s.mu.Unlock()
	err := s.gather(only)
	return s.Sources(), err
}

// listable: can the source of that name be asked for everything it has?
func (s *Shelf) listable(name string) error {
	var have []string
	for _, p := range s.plugins {
		if p.Name() == name {
			if !p.Listed() {
				return fmt.Errorf("%s can't be listed, only searched", p.Title())
			}
			return nil
		}
		have = append(have, p.Name())
	}
	return fmt.Errorf("no such source %s (there are %s)", quoted(name), strings.Join(have, ", "))
}

func (s *Shelf) gather(only string) error {
	defer func() {
		s.mu.Lock()
		s.busy = false
		s.mu.Unlock()
	}()
	for _, p := range s.plugins {
		name := p.Name()
		if (only != "" && name != only) || !p.Listed() {
			continue
		}
		found, err := p.Catalogue(s.get) // minutes, perhaps: never under the lock
		if err != nil {                  // one source down mustn't lose the others' shelves
			slog.Warn("bookshelf: a source could not be listed", "source", name, "err", err)
			why := err.Error()
			if r := []rune(why); len(r) > 200 {
				why = string(r[:200])
			}
			s.mu.Lock()
			st := s.status[name]
			st.Error, st.Tried = &why, seconds(s.now())
			s.status[name] = st
			s.mu.Unlock()
			continue
		}
		var placed []Item
		for _, it := range found {
			if it.Ref == "" || it.Title == "" {
				continue
			}
			it.Source = name
			placed = append(placed, place(Item{Item: it}, s.exact))
		}
		s.mu.Lock()
		all := make([]Item, 0, len(s.items)+len(placed))
		for _, i := range s.items {
			if i.Source != name {
				all = append(all, i)
			}
		}
		s.items = Merge(append(all, placed...))
		s.status[name] = SourceStatus{At: seconds(s.now()), Count: len(placed)}
		err = s.save() // after each source: a restart halfway through loses nothing gathered
		s.mu.Unlock()
		if err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.save() // a source that failed changed only its status: keep that too
}

// save writes the shelf to disk. The caller holds the lock.
func (s *Shelf) save() error {
	raw, err := json.MarshalIndent(kept{Items: s.items, Sources: s.status}, "", " ")
	if err == nil {
		err = writeFile(s.path, append(raw, '\n'))
	}
	if err != nil {
		return fmt.Errorf("the bookshelf could not be kept on disk: %w", err)
	}
	return nil
}

// writeFile replaces a file so that a power cut can never leave it half written: the new
// contents go to a temporary file beside it, which is synced and renamed over the old one, and
// then the directory is synced so the rename is on the disk too. A crash at any point leaves
// either the old version or the new.
func writeFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*.json")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Sources is the plugins, for the page: what each is, how much it gave and when.
func (s *Shelf) Sources() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{Busy: s.busy, Sources: []SourceInfo{}}
	for _, p := range s.plugins {
		info := SourceInfo{Name: p.Name(), Title: p.Title(), About: p.About(), Home: p.Home(), Exact: p.Exact(), Listed: p.Listed()}
		if got, ok := s.status[p.Name()]; ok {
			info.SourceStatus = &got
		}
		st.Sources = append(st.Sources, info)
	}
	return st
}

// Items is everything on the shelves, for a caller that needs to mark what is already owned.
func (s *Shelf) Items() []Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Item{}, s.items...)
}

// Run gathers once if never gathered or stale, then looks again each day, until ctx is done.
func (s *Shelf) Run(ctx context.Context) {
	for {
		if s.Stale() {
			if _, err := s.Refresh(""); err != nil {
				slog.Error("bookshelf: couldn't gather", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(24 * time.Hour):
		}
	}
}

// --- browsing -----------------------------------------------------------------------------

// quoted is a name inside an error message, as Python's repr wrote it: 'rococo'.
func quoted(s string) string {
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		return `"` + strings.ReplaceAll(s, `\`, `\\`) + `"`
	}
	return "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(s) + "'"
}

// Browse answers a path: none (the periods), [period] (its composers), [period, composer] (the
// composer's shelves, or straight to the works when there is only one shelf), or [period,
// composer, shelf] (the works). A wrong turn is an error that says which name was wrong.
func (s *Shelf) Browse(path []string) (Result, error) {
	if len(path) > 3 {
		return Result{}, errors.New("path is a list of up to three names: period, composer, shelf")
	}
	items := s.Items()
	res := Result{Path: []Crumb{}, Nodes: []Node{}, Items: []Item{}}
	if len(path) == 0 {
		for _, era := range eras {
			count, composers := 0, map[string]bool{}
			for _, i := range items {
				if i.Era == era.slug {
					count++
					composers[i.ComposerSlug] = true
				}
			}
			if count > 0 {
				res.Nodes = append(res.Nodes, Node{Slug: era.slug, Name: era.name, Sub: era.span, Count: count, Composers: len(composers)})
			}
		}
		total := len(items)
		res.Total = &total
		return res, nil
	}

	eraName, slugs := "", make([]string, len(eras))
	for n, era := range eras {
		slugs[n] = era.slug
		if era.slug == path[0] {
			eraName = era.name
		}
	}
	if eraName == "" {
		return Result{}, fmt.Errorf("no such period %s (there are %s)", quoted(path[0]), strings.Join(slugs, ", "))
	}
	res.Path = append(res.Path, Crumb{Slug: path[0], Name: eraName})
	items = filter(items, func(i Item) bool { return i.Era == path[0] })
	if len(path) == 1 {
		for _, g := range groupBy(items, func(i Item) string { return i.ComposerSlug }) {
			res.Nodes = append(res.Nodes, Node{Slug: g.key, Name: g.items[0].Composer, Sub: g.items[0].Dates, Count: len(g.items)})
		}
		sort.SliceStable(res.Nodes, func(a, b int) bool {
			if fa, fb := familyKey(res.Nodes[a].Name), familyKey(res.Nodes[b].Name); fa != fb {
				return fa < fb
			}
			return res.Nodes[a].Name < res.Nodes[b].Name
		})
		return res, nil
	}

	items = filter(items, func(i Item) bool { return i.ComposerSlug == path[1] })
	if len(items) == 0 {
		return Result{}, fmt.Errorf("nothing by %s on the %s shelves", quoted(path[1]), eraName)
	}
	dates := items[0].Dates
	res.Path = append(res.Path, Crumb{Slug: path[1], Name: items[0].Composer, Sub: &dates})
	groups := groupBy(items, func(i Item) string { return i.Group })
	if len(path) == 2 && len(groups) > 1 {
		for _, g := range groups {
			res.Nodes = append(res.Nodes, Node{Slug: slug(g.key), Name: g.key, Count: len(g.items)})
		}
		sort.SliceStable(res.Nodes, func(a, b int) bool { // by name, the odds and ends last
			if oa, ob := res.Nodes[a].Name == Other, res.Nodes[b].Name == Other; oa != ob {
				return ob
			}
			return res.Nodes[a].Name < res.Nodes[b].Name
		})
		return res, nil
	}
	if len(path) == 3 {
		found := false
		for _, g := range groups {
			if slug(g.key) == path[2] {
				res.Path = append(res.Path, Crumb{Slug: path[2], Name: g.key})
				items, found = g.items, true
				break
			}
		}
		if !found {
			return Result{}, fmt.Errorf("no shelf %s for %s", quoted(path[2]), items[0].Composer)
		}
	}
	// the works: set by set, and within a set in the order of their numbers
	res.Items = append(res.Items, items...)
	sort.SliceStable(res.Items, func(a, b int) bool {
		da, db := strings.ToLower(catalogue.AsciiFold(res.Items[a].Detail)), strings.ToLower(catalogue.AsciiFold(res.Items[b].Detail))
		if da != db {
			return da < db
		}
		return natural(res.Items[a].Title, res.Items[b].Title) < 0
	})
	return res, nil
}

func filter(items []Item, keep func(Item) bool) []Item {
	var out []Item
	for _, i := range items {
		if keep(i) {
			out = append(out, i)
		}
	}
	return out
}

type group struct {
	key   string
	items []Item
}

// groupBy sorts items into groups, the groups in the order each was first met.
func groupBy(items []Item, key func(Item) string) []group {
	var out []group
	at := map[string]int{}
	for _, i := range items {
		k := key(i)
		n, ok := at[k]
		if !ok {
			n = len(out)
			at[k] = n
			out = append(out, group{key: k})
		}
		out[n].items = append(out[n].items, i)
	}
	return out
}

// natural orders titles as a person would: "No. 9" before "No. 10". Each title is cut into
// words and numbers by turns; words compare without accents or capitals, numbers by size.
// Negative: a first; positive: b first; 0: the same.
func natural(a, b string) int {
	pa, pb := pieces(a), pieces(b)
	for i := 0; i < len(pa) && i < len(pb); i++ {
		var c int
		if i%2 == 1 { // numbers, however long: without leading zeros the longer is the larger
			na, nb := strings.TrimLeft(pa[i], "0"), strings.TrimLeft(pb[i], "0")
			if c = len(na) - len(nb); c == 0 {
				c = strings.Compare(na, nb)
			}
		} else {
			c = strings.Compare(strings.ToLower(catalogue.AsciiFold(pa[i])), strings.ToLower(catalogue.AsciiFold(pb[i])))
		}
		if c != 0 {
			return c
		}
	}
	return len(pa) - len(pb)
}

// pieces cuts "Op. 10 No. 3" into "Op. ", "10", " No. ", "3", "": words at the even places
// (perhaps empty), numbers at the odd.
func pieces(s string) []string {
	var out []string
	last := 0
	for _, at := range digits.FindAllStringIndex(s, -1) {
		out = append(out, s[last:at[0]], s[at[0]:at[1]])
		last = at[1]
	}
	return append(out, s[last:])
}
