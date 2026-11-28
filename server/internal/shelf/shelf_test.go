package shelf

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"piano/internal/catalogue"
	"piano/internal/sources"
)

// fake is a source that gives a list it was handed, or fails.
type fake struct {
	name            string
	exact, unlisted bool
	mu              sync.Mutex
	items           []sources.Item
	fail            string
	asked           func()
}

func (f *fake) Name() string  { return f.name }
func (f *fake) Title() string { return strings.ToUpper(f.name[:1]) + f.name[1:] }
func (f *fake) About() string { return "" }
func (f *fake) Home() string  { return "" }
func (f *fake) Exact() bool   { return f.exact }
func (f *fake) Listed() bool  { return !f.unlisted }
func (f *fake) Search(string, sources.Getter) ([]sources.Item, error) {
	return nil, nil
}
func (f *fake) Catalogue(sources.Getter) ([]sources.Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.asked != nil {
		f.asked()
	}
	if f.unlisted {
		return nil, nil
	}
	if f.fail != "" {
		return nil, errors.New(f.fail)
	}
	return f.items, nil
}
func (f *fake) set(items []sources.Item, fail string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.items, f.fail = items, fail
}

func lieder() []sources.Item {
	return []sources.Item{
		{Ref: "lc1", Title: "Ständchen", Composer: "Franz Schubert", Detail: "Schwanengesang, D.957", Group: "Lieder and songs", Formats: map[string]string{"mxl": "https://x/1.mxl"}, Auto: true},
		{Ref: "lc2", Title: "Der Erlkönig", Composer: "Franz Schubert", Group: "Lieder and songs", Formats: map[string]string{"mxl": "https://x/2.mxl"}, Auto: true},
		{Ref: "lc3", Title: "Die Lotosblume", Composer: "Schumann, Robert", Detail: "Myrthen", Group: "Lieder and songs", Formats: map[string]string{"mxl": "https://x/3.mxl"}, Auto: true},
	}
}

func piano() []sources.Item {
	return []sources.Item{
		{Ref: "a/1", Title: "Impromptu Op. 90 No. 3", Composer: "Schubert", Formats: map[string]string{"musicxml": "https://x/a"}},
		{Ref: "a/2", Title: "Fugue, BWV 846", Composer: "Bach", Group: "Fugue", Formats: map[string]string{"musicxml": "https://x/b"}},
		{Ref: "a/3", Title: "Vocalise", Composer: "F. Abt", ComposerDates: "1819–1885", Formats: map[string]string{"pdf": "https://x/c"}},
		{Ref: "a/4", Title: "A Tune", Composer: "N. Obody", Formats: map[string]string{"pdf": "https://x/d"}},
		{Ref: "", Title: "no ref: dropped", Composer: "Bach"},
		{Ref: "a/6", Title: "", Composer: "Bach"}, // no title: dropped
	}
}

func at(sec float64) func() time.Time {
	return func() time.Time { return time.Unix(0, int64(sec*1e9)) }
}

func open(t *testing.T, dir string, plugins []sources.Source, now func() time.Time) *Shelf {
	t.Helper()
	s, err := New(dir, plugins, now)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func refresh(t *testing.T, s *Shelf, only string) map[string]SourceInfo {
	t.Helper()
	st, err := s.Refresh(only)
	if err != nil {
		t.Fatal(err)
	}
	return byName(st)
}

func byName(st Status) map[string]SourceInfo {
	out := map[string]SourceInfo{}
	for _, x := range st.Sources {
		out[x.Name] = x
	}
	return out
}

type fixture struct {
	s             *Shelf
	dir           string
	lieder, piano *fake
	plugins       []sources.Source
}

func newFixture(t *testing.T) fixture {
	f := fixture{dir: t.TempDir(), lieder: &fake{name: "lieder", exact: true, items: lieder()}, piano: &fake{name: "piano", items: piano()}}
	f.plugins = []sources.Source{f.lieder, f.piano, &fake{name: "searchonly", unlisted: true}}
	f.s = open(t, f.dir, f.plugins, at(1e9))
	return f
}

func names[T any](xs []T, name func(T) string) []string {
	out := []string{}
	for _, x := range xs {
		out = append(out, name(x))
	}
	return out
}

func nodeName(n Node) string  { return n.Name }
func itemTitle(i Item) string { return i.Title }
func composer(i Item) string  { return i.Composer }

func browse(t *testing.T, s *Shelf, path ...string) Result {
	t.Helper()
	r, err := s.Browse(path)
	if err != nil {
		t.Fatalf("Browse(%v): %v", path, err)
	}
	return r
}

func TestGatheredFromEveryListingSourceAndKeptOnDisk(t *testing.T) {
	f := newFixture(t)
	if !f.s.Stale() || len(f.s.Items()) != 0 {
		t.Fatal("a new shelf is empty and due a gathering")
	}
	st := refresh(t, f.s, "")
	if st["lieder"].Count != 3 || st["piano"].Count != 4 || st["searchonly"].Listed || st["searchonly"].SourceStatus != nil || !st["lieder"].Listed {
		t.Errorf("status = %+v", st)
	}
	if st["lieder"].At != 1e9 || st["lieder"].Error != nil || !st["lieder"].Exact || st["piano"].Exact || st["lieder"].Title != "Lieder" {
		t.Errorf("lieder = %+v", st["lieder"])
	}
	if f.s.Stale() {
		t.Error("just gathered, yet stale")
	}
	again := open(t, f.dir, f.plugins, at(1e9+60))
	if len(again.Items()) != 7 || again.Stale() {
		t.Errorf("%d items kept, stale %v", len(again.Items()), again.Stale())
	}
	if !open(t, f.dir, f.plugins, at(1e9+8*86400)).Stale() { // a week on
		t.Error("a week on it should be stale")
	}
	for _, i := range again.Items() {
		if i.Ref == "lc2" && (i.Era != "romantic" || i.ComposerSlug != "schubert" || !i.Exact || i.Source != "lieder") {
			t.Errorf("erlkönig = %+v", i)
		}
		if i.Source == "piano" && i.Exact {
			t.Errorf("%s is read from a page, not exact", i.Ref)
		}
	}
	var kept struct {
		Items   []map[string]any
		Sources map[string]map[string]any
	}
	raw, err := os.ReadFile(filepath.Join(f.dir, "scores", "shelf.json"))
	if err != nil || json.Unmarshal(raw, &kept) != nil {
		t.Fatalf("shelf.json: %v", err)
	}
	if kept.Sources["piano"]["count"] != 4.0 || len(kept.Items) != 7 || kept.Sources["searchonly"] != nil {
		t.Errorf("kept %d items, sources %v", len(kept.Items), kept.Sources)
	}
	left, _ := filepath.Glob(filepath.Join(f.dir, "scores", "*"))
	if len(left) != 1 {
		t.Errorf("a temporary file was left behind: %v", left)
	}
}

func TestBrowsingGoesPeriodComposerShelfWork(t *testing.T) {
	f := newFixture(t)
	refresh(t, f.s, "")
	top := browse(t, f.s)
	type era struct {
		slug             string
		count, composers int
	}
	var got []era
	for _, n := range top.Nodes {
		got = append(got, era{n.Slug, n.Count, n.Composers})
	}
	// only the periods with something in
	if want := []era{{"baroque", 1, 1}, {"romantic", 5, 3}, {"other", 1, 1}}; !reflect.DeepEqual(got, want) {
		t.Errorf("top = %v, want %v", got, want)
	}
	if top.Total == nil || *top.Total != 7 || top.Nodes[0].Name != "Baroque" || top.Nodes[0].Sub != "1600–1750" {
		t.Errorf("top = %+v", top)
	}
	if got := names(browse(t, f.s, "romantic").Nodes, nodeName); !reflect.DeepEqual(got, []string{"Franz Abt", "Franz Schubert", "Robert Schumann"}) {
		t.Errorf("romantic = %v", got)
	}
	schubert := browse(t, f.s, "romantic", "schubert")
	if len(schubert.Path) != 2 || schubert.Path[0].Name != "Romantic" || schubert.Path[1].Name != "Franz Schubert" ||
		schubert.Path[0].Sub != nil || schubert.Path[1].Sub == nil || *schubert.Path[1].Sub != "1797–1828" {
		t.Errorf("path = %+v", schubert.Path)
	}
	if n := schubert.Nodes; len(n) != 2 || n[0].Name != "Impromptus" || n[0].Count != 1 || n[1].Name != "Lieder and songs" || n[1].Count != 2 || n[1].Slug != "lieder-and-songs" {
		t.Errorf("schubert's shelves = %+v", n)
	}
	songs := browse(t, f.s, "romantic", "schubert", "lieder-and-songs")
	if got := names(songs.Items, itemTitle); !reflect.DeepEqual(got, []string{"Der Erlkönig", "Ständchen"}) || songs.Path[2].Name != "Lieder and songs" {
		t.Errorf("lieder = %v, path %+v", got, songs.Path)
	}
	schumann := browse(t, f.s, "romantic", "schumann") // one shelf only: straight to the works
	if len(schumann.Nodes) != 0 || !reflect.DeepEqual(names(schumann.Items, itemTitle), []string{"Die Lotosblume"}) {
		t.Errorf("schumann = %+v", schumann)
	}
	if got := browse(t, f.s, "baroque", "bach-js").Items[0].Group; got != "Fugue" {
		t.Errorf("bach's fugue is on the shelf %q", got)
	}
	if got := browse(t, f.s, "other").Nodes[0].Name; got != "N. Obody" {
		t.Errorf("other = %q", got)
	}
	// nothing is null for the page: an empty list is []
	raw, _ := json.Marshal(browse(t, f.s, "romantic"))
	if !strings.Contains(string(raw), `"items":[]`) || strings.Contains(string(raw), "null") || strings.Contains(string(raw), "total") {
		t.Errorf("romantic as JSON: %s", raw)
	}
	raw, _ = json.Marshal(browse(t, open(t, t.TempDir(), nil, nil)))
	if string(raw) != `{"path":[],"nodes":[],"items":[],"total":0}` {
		t.Errorf("an empty shelf as JSON: %s", raw)
	}
}

func TestAWrongTurnIsRefusedByName(t *testing.T) {
	f := newFixture(t)
	refresh(t, f.s, "")
	for _, c := range []struct {
		path []string
		why  string
	}{
		{[]string{"rococo"}, "no such period 'rococo' (there are baroque, classical, romantic, modern, other)"},
		{[]string{"romantic", "bach-js"}, "nothing by 'bach-js' on the Romantic shelves"},
		{[]string{"romantic", "schubert", "operas"}, "no shelf 'operas' for Franz Schubert"},
		{[]string{"a", "b", "c", "d"}, "path is a list of up to three names: period, composer, shelf"},
		{[]string{"", "", ""}, "no such period '' (there are baroque, classical, romantic, modern, other)"},
	} {
		if _, err := f.s.Browse(c.path); err == nil || err.Error() != c.why {
			t.Errorf("Browse(%v) = %v, want %q", c.path, err, c.why)
		}
	}
}

func TestASourceThatFailsKeepsItsLastListAndSaysWhy(t *testing.T) {
	f := newFixture(t)
	refresh(t, f.s, "")
	f.lieder.set(lieder(), "github is down "+strings.Repeat("é", 300))
	f.piano.set(piano()[:1], "")
	f.s.now = at(1e9 + 60)
	st := refresh(t, f.s, "")
	if l := st["lieder"]; l.Count != 3 || l.Error == nil || !strings.Contains(*l.Error, "github is down") || len([]rune(*l.Error)) != 200 || l.At != 1e9 || l.Tried != 1e9+60 {
		t.Errorf("lieder = %+v", l.SourceStatus)
	}
	if p := st["piano"]; p.Count != 1 || p.Error != nil || p.Tried != 0 {
		t.Errorf("piano = %+v", p.SourceStatus)
	}
	if n := len(f.s.Items()); n != 4 {
		t.Errorf("%d items, want 4", n)
	}
	if st := refresh(t, f.s, "piano"); st["piano"].Count != 1 {
		t.Errorf("piano alone = %+v", st["piano"])
	}
	// and it comes back
	f.lieder.set(lieder()[:2], "")
	if st := refresh(t, f.s, "lieder"); st["lieder"].Count != 2 || st["lieder"].Error != nil || st["lieder"].Tried != 0 || len(f.s.Items()) != 3 {
		t.Errorf("lieder = %+v", st["lieder"].SourceStatus)
	}
}

func TestASourceThatHasNeverAnsweredSaysWhy(t *testing.T) {
	f := newFixture(t)
	f.lieder.set(nil, "no route")
	st := refresh(t, f.s, "")
	if l := st["lieder"]; l.SourceStatus == nil || l.At != 0 || l.Count != 0 || l.Error == nil || *l.Error != "no route" || l.Tried != 1e9 {
		t.Errorf("lieder = %+v", l.SourceStatus)
	}
	if !f.s.Stale() {
		t.Error("a source that has given nothing is still owed a gathering")
	}
}

func TestRefreshingOnlyASourceThatCannotBeListedIsRefused(t *testing.T) {
	f := newFixture(t)
	for only, why := range map[string]string{
		"nosuch":     "no such source 'nosuch' (there are lieder, piano, searchonly)",
		"searchonly": "Searchonly can't be listed, only searched",
	} {
		if _, err := f.s.Refresh(only); err == nil || err.Error() != why {
			t.Errorf("Refresh(%q) = %v, want %q", only, err, why)
		}
	}
	if st := f.s.Sources(); st.Busy {
		t.Error("a refused refresh left the shelf busy")
	}
}

func TestOneGatheringAtATime(t *testing.T) {
	f := newFixture(t)
	inside, release := make(chan struct{}), make(chan struct{})
	f.lieder.asked = func() { close(inside); <-release }
	done := make(chan Status)
	go func() { st, _ := f.s.Refresh(""); done <- st }()
	<-inside
	if st, err := f.s.Refresh(""); err != nil || !st.Busy {
		t.Errorf("a second refresh while one runs: %+v, %v", st, err)
	}
	if !f.s.Sources().Busy {
		t.Error("not busy while gathering")
	}
	browse(t, f.s) // browsing never waits on the network
	f.lieder.asked = nil
	close(release)
	if st := <-done; st.Busy || byName(st)["piano"].Count != 4 {
		t.Errorf("after gathering: %+v", st)
	}
}

func TestRunGathersWhenStaleAndStopsWhenTold(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	f.piano.asked = cancel // the last source asked: the gathering is under way
	done := make(chan struct{})
	go func() { f.s.Run(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
	if len(f.s.Items()) != 7 || f.s.Stale() {
		t.Errorf("%d items after Run, stale %v", len(f.s.Items()), f.s.Stale())
	}
}

func TestWritingFailsLoudly(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.dir, "scores", "shelf.json")
	if err := os.Mkdir(path, 0o755); err != nil { // a directory where the file goes: it cannot be replaced
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "x"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Refresh(""); err == nil {
		t.Error("the shelf could not be kept, and nothing was said")
	}
	if f.s.Sources().Busy {
		t.Error("left busy after failing")
	}
	file := filepath.Join(t.TempDir(), "file")
	os.WriteFile(file, nil, 0o644)
	if _, err := New(file, nil, nil); err == nil {
		t.Error("a shelf in a place that is not a directory")
	}
}

func TestACorruptFileIsSetAsideNotFatal(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "scores"), 0o755)
	path := filepath.Join(dir, "scores", "shelf.json")
	os.WriteFile(path, []byte(`{"items": [{"ref": `), 0o644)
	s := open(t, dir, nil, nil)
	if len(s.Items()) != 0 {
		t.Error("items out of a broken file")
	}
	if _, err := os.Stat(path + ".corrupt"); err != nil {
		t.Errorf("the broken file was not kept for a post-mortem: %v", err)
	}
	for _, empty := range []string{`{}`, `{"items": null, "sources": null}`} {
		os.WriteFile(path, []byte(empty), 0o644)
		if s := open(t, dir, nil, nil); len(s.Items()) != 0 || s.Items() == nil {
			t.Errorf("%s: %v", empty, s.Items())
		}
	}
}

func TestGenresAndPeriods(t *testing.T) {
	for title, want := range map[string]string{
		"Nocturne, Op. 9, No. 2": "Nocturnes", "Étude Op. 10 No. 3": "Études", "Maple Leaf Rag": "Rags",
		"Le Courage": Other, "Piano Sonata No. 14": "Sonatas", "Sonatina in G": "Sonatinas",
		"Three Rags": "Rags", "Ragtime Dance": "Dances", "Bragging": Other, "Fantasie-Impromptu": "Impromptus",
		"Lieder ohne Worte": "Lieder and songs", "Zwei Lied": "Lieder and songs", "Songs of Travel": "Lieder and songs",
		"Wiegenlied": Other, "Praeludium und Fuge": "Preludes", "": Other,
	} {
		if got := genreOf(title); got != want {
			t.Errorf("genreOf(%q) = %q, want %q", title, got, want)
		}
	}
	for born, want := range map[int]string{1685: "baroque", 1729: "baroque", 1730: "classical", 1756: "classical", 1790: "romantic",
		1810: "romantic", 1870: "modern", 1875: "modern", 0: "other"} {
		if got := eraOf(born); got != want {
			t.Errorf("eraOf(%d) = %q, want %q", born, got, want)
		}
	}
}

func TestAnAsapSetIsItsShelf(t *testing.T) {
	a := sources.AsapScores([]string{"Chopin/Ballades/1/xml_score.musicxml"})[0]
	if got := Place(a); got.Group != "Ballades" || got.Composer != "Frédéric Chopin" || !got.Exact {
		t.Errorf("got %+v", got)
	}
}

func TestOpenScoreDatesAndInitialsFilePeopleProperly(t *testing.T) {
	faisst := Place(sources.Item{Source: "openscore", Ref: "lc7", Title: "Lied", Composer: "Clara Mathilda Faisst", ComposerDates: "1872–1948"})
	if faisst.Era != "modern" || faisst.Dates != "1872–1948" || faisst.ComposerSlug != "clara-mathilda-faisst" {
		t.Errorf("faisst = %+v", faisst)
	}
	// Mutopia's tag is for the piece; the composer's period is what the library says
	chopin := Place(sources.Item{Source: "mutopia", Ref: "9", Title: "Nocturne", Composer: "F. F. Chopin", ComposerDates: "1810–1849", Era: "classical"})
	if chopin.Composer != "Frédéric Chopin" || chopin.Era != "romantic" || chopin.Group != "Nocturnes" || chopin.Exact {
		t.Errorf("chopin = %+v", chopin)
	}
	// nobody known and no dates: the source's word for the period is all there is
	if got := p("Zed Example", "", "mutopia", "classical"); got.Era != "classical" {
		t.Errorf("era = %q", got.Era)
	}
	if got := p("", "", "nosuchsource", ""); got.Composer != "Unknown composer" || got.ComposerSlug != "unknown-composer" || got.Era != "other" || got.Exact || got.Formats == nil {
		t.Errorf("nobody = %+v", got)
	}
	if got := p("   ", "", "mutopia", ""); got.Composer != "" || got.ComposerSlug != "unknown" {
		t.Errorf("blank = %+v", got)
	}
}

// --- one composer, one name ---------------------------------------------------------------

func p(composer, dates, source, era string) Item {
	return Place(sources.Item{Source: source, Ref: "r", Title: "Piece", Composer: composer, ComposerDates: sources.Dates(dates), Era: era})
}

func TestAComposerHasOneNameHoweverASourceSpellsThem(t *testing.T) {
	for _, c := range []struct{ spelt, dates, name, shown string }{
		{"C. Czerny", "1791–1857", "Carl Czerny", "1791–1857"},                      // initials: family + first letter
		{"C. L. Hanon", "1819-1900", "Charles-Louis Hanon", "1819–1900"},            // the source's hyphen tidied
		{"J. F. F. Burgmüller", "1806–1874", "Friedrich Burgmüller", "1806–1874"},   // known by his second name
		{"F. Mendelssohn-Bartholdy", "1809–1847", "Felix Mendelssohn", "1809–1847"}, // the library's composer
		{"C.-V. Alkan", "1813–1888", "Charles-Valentin Alkan", "1813–1888"},
		{"J. Strauss Jr.", "1825–1899", "Johann Strauss II", "1825–1899"},
		{"L. Streabbog (J. L. Gobbaerts)", "1835–1886", "Louis Streabbog", "1835–1886"},
		{"Guy d’ Hardelot", "", "Guy d’Hardelot", "1858–1936"},
		{"Clara Schumann", "", "Clara Schumann", "1819–1896"}, // and not Robert
		{"Fanny Hensel", "", "Fanny Hensel", "1805–1847"},
		{"Augusta Mary Anne Holmès", "", "Augusta Holmès", "1847–1903"},
		{"Queen of the Hawaiian Islands Liliuokalani", "", "Liliʻuokalani", "1838–1917"},
		{"D. Pejacsevich", "", "Dora Pejačević", "1885–1923"},
		{"A. Dvořák", "1841 - 1904", "Antonín Dvořák", "1841–1904"},
		{"Somebody  New", " 1900 - ", "Somebody New", "1900–"},
	} {
		got := p(c.spelt, c.dates, "mutopia", "")
		if got.Composer != c.name || got.Dates != c.shown {
			t.Errorf("%q: got %q %q, want %q %q", c.spelt, got.Composer, got.Dates, c.name, c.shown)
		}
		if want := strings.Join(strings.Fields(c.spelt), " "); got.ComposerRaw != want { // what the source said is kept
			t.Errorf("%q: composer_raw = %q", c.spelt, got.ComposerRaw)
		}
	}
}

func TestTheSamePersonFromTwoSourcesIsOneShelf(t *testing.T) {
	if a, b := p("S. Joplin", "1868–1917", "mutopia", ""), p("Scott Joplin", "1868–1917", "openscore", ""); a.ComposerSlug != b.ComposerSlug || a.ComposerSlug != "scott-joplin" {
		t.Errorf("joplin: %q and %q", a.ComposerSlug, b.ComposerSlug)
	}
	if p("Clara Schumann", "", "mutopia", "").Era != "romantic" || p("Fanny Hensel", "", "mutopia", "").Era != "romantic" {
		t.Error("Clara Schumann and Fanny Hensel are Romantics")
	}
	if p("Clara Schumann", "", "mutopia", "").ComposerSlug == p("Schumann, Robert", "", "mutopia", "").ComposerSlug {
		t.Error("Clara is not Robert")
	}
}

func TestInitialsOnlyMatchOnePersonBornThatYear(t *testing.T) {
	if got := p("C. Czerny", "1900–1950", "mutopia", "").Composer; got != "C. Czerny" { // another Czerny altogether
		t.Errorf("got %q", got)
	}
	if got := p("R. Kumar", "1988–", "mutopia", ""); got.Composer != "R. Kumar" || got.Dates != "1988–" || got.Era != "modern" { // nobody we know: left as given
		t.Errorf("got %+v", got)
	}
	if got := p("Kruetzer", "?–?", "mutopia", "").Dates; got != "" { // a source's "don't know" isn't dates
		t.Errorf("dates = %q", got)
	}
}

func TestInitialsJoinTheFullNameAnotherSourceGave(t *testing.T) {
	// Nobody's table knows Zed Example; one source spells him out, another gives initials.
	items := []Item{p("Zed Quincy Example", "1850–1900", "openscore", ""), p("Z. Q. Example", "1850–1900", "mutopia", ""),
		p("Z. Example", "", "mutopia", ""), p("Y. Example", "1850–1900", "mutopia", ""), p("Z. Example", "1700–1750", "mutopia", "")}
	merged := Merge(items)
	if got, want := names(merged, composer), []string{"Zed Quincy Example", "Zed Quincy Example", "Zed Quincy Example", "Y. Example", "Z. Example"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	if merged[1].ComposerSlug != merged[0].ComposerSlug || merged[2].Dates != "1850–1900" || merged[2].Era != "romantic" {
		t.Errorf("merged = %+v", merged)
	}
	if merged[1].ComposerRaw != "Z. Q. Example" || items[1].Composer != "Z. Q. Example" {
		t.Error("what the source said is kept, and the list handed in is left alone")
	}
	if !reflect.DeepEqual(Merge(merged), merged) { // and again changes nothing
		t.Error("merging twice changed something")
	}
	two := []Item{p("Zed Example", "1850–1900", "openscore", ""), p("Zoe Example", "1850–1900", "openscore", ""), p("Z. Example", "", "mutopia", "")}
	if got := Merge(two)[2].Composer; got != "Z. Example" { // two fit: neither
		t.Errorf("got %q", got)
	}
	// a full name first seen without dates takes them from a later item that has them
	late := Merge([]Item{p("Zed Example", "", "openscore", ""), p("Zed Example", "1850–1900", "openscore", ""), p("Z. Example", "1851–1900", "mutopia", "")})
	if late[2].Composer != "Z. Example" {
		t.Errorf("born another year, yet joined: %+v", late[2])
	}
	if got := Merge(nil); got == nil || len(got) != 0 {
		t.Errorf("Merge(nil) = %v", got)
	}
}

func TestAShelfGatheredBeforeIsFiledAgainOnStart(t *testing.T) {
	// A list kept on disk under an old spelling is tidied on start, without asking the sources.
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "scores"), 0o755)
	old := `{"items": [
	 {"source": "mutopia", "ref": "r", "title": "Piece", "composer": "S. Joplin", "composer_raw": "S. Joplin", "composer_slug": "s-joplin",
	  "composer_dates": "1868–1917", "dates": "1988–", "era": "modern", "group": "Other pieces", "exact": false},
	 {"source": "mutopia", "ref": "r2", "title": "Piece", "composer": "C. Czerny", "composer_slug": "carl-czerny",
	  "composer_dates": "1791–1857", "dates": "1791–1857", "era": "classical", "group": "Other pieces", "exact": false}],
	 "sources": {}}`
	os.WriteFile(filepath.Join(dir, "scores", "shelf.json"), []byte(old), 0o644)
	s := open(t, dir, nil, nil)
	if got := names(s.Items(), composer); !reflect.DeepEqual(got, []string{"Scott Joplin", "Carl Czerny"}) {
		t.Errorf("got %v", got)
	}
	if j := s.Items()[0]; j.Era != "romantic" || j.Dates != "1868–1917" || j.ComposerSlug != "scott-joplin" {
		t.Errorf("joplin = %+v", j)
	}
}

func TestComposersSortByFamilyNameNotASuffix(t *testing.T) {
	m := &fake{name: "m", items: []sources.Item{
		{Ref: "1", Title: "Waltz", Composer: "J. Strauss Jr.", ComposerDates: "1825–1899"},
		{Ref: "2", Title: "March", Composer: "J. P. Sousa", ComposerDates: "1854–1932"},
		{Ref: "3", Title: "Song", Composer: "Robert Franz", ComposerDates: "1815–1892"}}}
	s := open(t, t.TempDir(), []sources.Source{m}, nil)
	refresh(t, s, "")
	if got := names(browse(t, s, "romantic").Nodes, nodeName); !reflect.DeepEqual(got, []string{"Robert Franz", "John Philip Sousa", "Johann Strauss II"}) {
		t.Errorf("got %v", got)
	}
}

func TestWorksAreInNumberOrderWithinTheirSet(t *testing.T) {
	var items []sources.Item
	for i, title := range []string{"Étude No. 10", "Etude No. 9", "Étude No. 2 bis", "Etude No. 2", "Étude No. 007", "Etude", "Étude No. 100000000000000000000", "Etude No. 99999999999999999999"} {
		items = append(items, sources.Item{Ref: string(rune('a' + i)), Title: title, Composer: "Chopin", Detail: "Op. 10"})
	}
	items = append(items, sources.Item{Ref: "z", Title: "Étude No. 1", Composer: "Chopin", Detail: "op. 25"},
		sources.Item{Ref: "y", Title: "Étude No. 3", Composer: "Chopin"})
	s := open(t, t.TempDir(), []sources.Source{&fake{name: "m", items: items}}, nil)
	refresh(t, s, "")
	want := []string{"Étude No. 3", "Etude", "Etude No. 2", "Étude No. 2 bis", "Étude No. 007", "Etude No. 9", "Étude No. 10",
		"Etude No. 99999999999999999999", "Étude No. 100000000000000000000", "Étude No. 1"}
	if got := names(browse(t, s, "romantic", "chopin").Items, itemTitle); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// --- held to pianod itself ------------------------------------------------------------------

func TestDataIsWhatPythonHas(t *testing.T) {
	var want struct {
		People    [][]any
		Spellings map[string]string
	}
	readJSON(t, "testdata/people.json", &want)
	if len(people) != len(want.People) || len(want.People) < 30 {
		t.Fatalf("%d people here, %d in shelf_data.py", len(people), len(want.People))
	}
	for i, w := range want.People {
		if got := people[i]; got.name != w[0] || float64(got.born) != w[1] || float64(got.died) != w[2] {
			t.Errorf("person %d = %+v, shelf_data.py has %v", i, got, w)
		}
	}
	if !reflect.DeepEqual(spellings, want.Spellings) {
		t.Errorf("spellings differ from shelf_data.py's")
	}
	for _, x := range people { // nobody here is hidden by another of the same key
		if got := peopleByKey[catalogue.Key(x.name)]; got != x {
			t.Errorf("%s is found as %+v", x.name, got)
		}
	}
}

func readJSON(t *testing.T, path string, into any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func asJSON(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// same reports the first place two JSON values differ, so a mismatch names the field.
func same(t *testing.T, where string, got, want any) bool {
	t.Helper()
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			t.Errorf("%s: got %v, Python gives an object", where, got)
			return false
		}
		for k := range g {
			if _, ok := w[k]; !ok {
				t.Errorf("%s: has %q = %v, which Python does not give", where, k, g[k])
				return false
			}
		}
		for k, wv := range w {
			gv, ok := g[k]
			if !ok {
				t.Errorf("%s: no %q (Python gives %v)", where, k, wv)
				return false
			}
			if !same(t, where+"."+k, gv, wv) {
				return false
			}
		}
		return true
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			t.Errorf("%s: got %v, Python gives %d things: %v", where, got, len(w), want)
			return false
		}
		for i := range w {
			if !same(t, where+"["+string(rune('0'+i%10))+"]", g[i], w[i]) {
				return false
			}
		}
		return true
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: got %v, Python gives %v", where, got, want)
		return false
	}
	return true
}

// pythonPlugins are fakes named as the real sources are, giving what pianod's own sources gave
// (testdata/python_given.json: items as its parsers made them, before filing).
func pythonPlugins(t *testing.T) []sources.Source {
	var given map[string][]sources.Item
	readJSON(t, "testdata/python_given.json", &given)
	var out []sources.Source
	for _, real := range sources.Plugins() {
		out = append(out, &pythonSource{Source: real, items: given[real.Name()]})
	}
	return out
}

type pythonSource struct {
	sources.Source
	items []sources.Item
	fail  string
}

func (p *pythonSource) Catalogue(sources.Getter) ([]sources.Item, error) {
	if p.fail != "" {
		return nil, errors.New(p.fail)
	}
	return p.items, nil
}

// The fixtures in testdata/python_*.json were made by pianod's shelf.py from one small
// catalogue: what its sources gave, the shelf.json it wrote, and what it answered to every path.
// The port gathers the same catalogue and must write and answer the same, field for field.
func TestGatheringWritesWhatPianodWrote(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, pythonPlugins(t), at(1e9))
	st, err := s.Refresh("")
	if err != nil {
		t.Fatal(err)
	}
	var got, want, answers map[string]any
	readJSON(t, filepath.Join(dir, "scores", "shelf.json"), &got)
	readJSON(t, "testdata/python_shelf.json", &want)
	readJSON(t, "testdata/python_browse.json", &answers)
	same(t, "shelf.json", got, want)
	same(t, "sources", asJSON(t, st), answers["sources"])

	for _, p := range s.plugins {
		if p.Name() == "openscore" {
			p.(*pythonSource).fail = "github is down " + strings.Repeat("x", 300)
		}
	}
	s.now = at(1e9 + 60.5)
	st, err = s.Refresh("")
	if err != nil {
		t.Fatal(err)
	}
	same(t, "sources after a failure", asJSON(t, st), answers["sources_after_a_failure"])
}

func TestAShelfPianodWroteLoadsAndBrowsesTheSame(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "scores"), 0o755)
	raw, err := os.ReadFile("testdata/python_shelf.json")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "scores", "shelf.json"), raw, 0o644)
	s := open(t, dir, pythonPlugins(t), at(1e9+60))
	if s.Stale() {
		t.Error("pianod gathered a minute ago, yet stale")
	}
	var answers struct {
		Cases []struct {
			Path   []string
			Result any
			Error  string
		}
	}
	readJSON(t, "testdata/python_browse.json", &answers)
	if len(answers.Cases) < 30 {
		t.Fatalf("only %d cases", len(answers.Cases))
	}
	for _, c := range answers.Cases {
		got, err := s.Browse(c.Path)
		where := "browse " + strings.Join(c.Path, "/")
		switch {
		case c.Error != "":
			if err == nil || err.Error() != c.Error {
				t.Errorf("%s: %v, Python says %q", where, err, c.Error)
			}
		case err != nil:
			t.Errorf("%s: %v", where, err)
		default:
			same(t, where, asJSON(t, got), c.Result)
		}
	}
}
