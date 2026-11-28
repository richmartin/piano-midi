package sources

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func at(sec int64) func() time.Time { return func() time.Time { return time.Unix(sec, 0) } }

const mutopiaPage = `<table class="table-bordered result-table"> <tr><td>Nocturne</td> <td>by F. F. Chopin (1810–1849)</td>
<td>Op. 9, No. 2</td> <td>&nbsp;</td> </tr><tr> <td>for Piano</td> <td>1833</td> <td>Romantic</td> <td></td> </tr><tr>
<td>G. Schirmer, New York, 1881</td> <td><a href="../legal.html#ccasa">Creative Commons Attribution-ShareAlike 3.0</a></td>
<td><a href="piece-info.cgi?id=1590">More Information</a></td> <td>2014/12/18</td> </tr><tr>
<td>Download: <a href="https://www.mutopiaproject.org/ftp/C/n2/n2.ly">.ly file</a></td>
<td><a href="https://www.mutopiaproject.org/ftp/C/n2/n2.mid">.mid file</a></td>
<td><a href="https://www.mutopiaproject.org/ftp/C/n2/n2-a4.pdf">A4 .pdf</a></td></tr></table>`

func TestMutopiaResultsParse(t *testing.T) {
	got := ParseMutopia(mutopiaPage)
	if len(got) != 1 {
		t.Fatalf("%d results, want 1", len(got))
	}
	want := Item{
		Source: "mutopia", Ref: "1590", Title: "Nocturne, Op. 9, No. 2", Composer: "F. F. Chopin",
		ComposerDates: "1810–1849", Detail: "1833 · G. Schirmer, New York, 1881", Instrument: "Piano",
		Style: "Romantic", Licence: "Creative Commons Attribution-ShareAlike 3.0",
		Formats: map[string]string{
			"ly":  "https://www.mutopiaproject.org/ftp/C/n2/n2.ly",
			"mid": "https://www.mutopiaproject.org/ftp/C/n2/n2.mid",
			"pdf": "https://www.mutopiaproject.org/ftp/C/n2/n2-a4.pdf",
		},
		Page: "https://www.mutopiaproject.org/cgibin/piece-info.cgi?id=1590", Auto: true,
	}
	if !reflect.DeepEqual(got[0], want) {
		t.Errorf("got  %+v\nwant %+v", got[0], want)
	}
	for _, page := range []string{"", "<html>nothing found</html>",
		`<table class="table-bordered result-table"><td>too</td><td>few</td></table>`} {
		if got := ParseMutopia(page); len(got) != 0 {
			t.Errorf("ParseMutopia(%q) = %+v, want nothing", page, got)
		}
	}
}

func TestMutopiaWithoutAnInfoLinkOrASeparateOpus(t *testing.T) {
	cells := []string{"Nocturne Op. 9", "by Anonymous", "Op. 9", "", "for Piano", "&nbsp;", "&nbsp;", "", "", ""}
	page := `<table class="table-bordered result-table"><td>` + strings.Join(cells, "</td><td>") + `</td>` +
		`<td><a href="https://www.mutopiaproject.org/ftp/x/a.zip">zip</a><a href="https://www.mutopiaproject.org/ftp/x/a.pdf">pdf</a></td></table>`
	got := ParseMutopia(page)
	if len(got) != 1 {
		t.Fatalf("%d results, want 1", len(got))
	}
	r := got[0]
	if r.Title != "Nocturne Op. 9" || r.Composer != "Anonymous" || r.ComposerDates != "" || r.Detail != "" || r.Style != "" {
		t.Errorf("got %+v", r)
	}
	// nothing the piano can take by itself, and no page of its own: the search page stands in
	if r.Auto || r.Ref != "" || r.Page != mutopiaURL || !reflect.DeepEqual(r.Formats, map[string]string{"pdf": "https://www.mutopiaproject.org/ftp/x/a.pdf"}) {
		t.Errorf("got %+v", r)
	}
}

func TestIMSLPResultsLinkOutAndADeadSourceDoesntEmptyTheList(t *testing.T) {
	data := `{"query": {"search": [{"title": "Gymnopédies (Satie, Erik)"}, {"title": "Category:Satie"}]}}`
	var asked []string
	get := func(url string) ([]byte, error) {
		asked = append(asked, url)
		if strings.Contains(url, "imslp") {
			return []byte(data), nil
		}
		return nil, errors.New("mutopia is down")
	}
	got := Search("  satie ", nil, get)
	if len(got) != 1 {
		t.Fatalf("%d results, want 1: %+v", len(got), got)
	}
	r := got[0]
	if r.Source != "imslp" || r.Composer != "Erik Satie" || r.Title != "Gymnopédies" || r.Auto || r.Ref != "Gymnopédies (Satie, Erik)" {
		t.Errorf("got %+v", r)
	}
	if r.Page != "https://imslp.org/wiki/Gymnop%C3%A9dies_%28Satie%2C_Erik%29" {
		t.Errorf("page = %s", r.Page)
	}
	if r.Formats == nil {
		t.Error("formats must be {} for the page, not null")
	}
	var mutopia, imslp string
	for _, u := range asked {
		if strings.HasPrefix(u, mutopiaURL) {
			mutopia = u
		}
		if strings.HasPrefix(u, imslpURL) {
			imslp = u
		}
	}
	if mutopia != mutopiaURL+"?searchingfor=satie&Instrument=Piano" {
		t.Errorf("mutopia was asked %q", mutopia)
	}
	if imslp != imslpURL+"?action=query&list=search&srsearch=satie&srnamespace=0&srlimit=20&format=json" {
		t.Errorf("imslp was asked %q", imslp)
	}
}

func TestSearchAsksOnlyWhatItIsToldAndNothingForNoQuery(t *testing.T) {
	asked := 0
	get := func(url string) ([]byte, error) {
		asked++
		return []byte(`{"query": {"search": [{"title": "Gymnopédies (Satie, Erik)"}]}}`), nil
	}
	if got := Search("   ", nil, get); got == nil || len(got) != 0 || asked != 0 {
		t.Errorf("an empty query gave %+v after %d requests", got, asked)
	}
	if got := Search("satie", []string{"imslp", "nosuchsource"}, get); len(got) != 1 || asked != 1 {
		t.Errorf("got %+v after %d requests", got, asked)
	}
	long := strings.Repeat("é ", 200)
	var sent string
	Search(long, []string{"imslp"}, func(url string) ([]byte, error) { sent = url; return []byte(`{}`), nil })
	if want := "srsearch=" + strings.Repeat("%C3%A9+", 60) + "&"; !strings.Contains(sent, want) { // 120 characters, not bytes
		t.Errorf("a long query was sent as %q", sent)
	}
}

func TestWhatPlaysByItselfLeadsTheList(t *testing.T) {
	a := fake{name: "a", found: []Item{{Ref: "1", Auto: false}, {Ref: "2", Auto: true}}}
	b := fake{name: "b", found: []Item{{Ref: "3", Auto: false}, {Ref: "4", Auto: true}}}
	got := searchIn([]Source{a, b}, "x", nil, nil)
	var refs []string
	for _, i := range got {
		refs = append(refs, i.Ref)
	}
	if strings.Join(refs, "") != "2413" {
		t.Errorf("order = %v", refs)
	}
}

type fake struct {
	name  string
	found []Item
}

func (f fake) Name() string                          { return f.name }
func (f fake) Title() string                         { return f.name }
func (f fake) About() string                         { return "" }
func (f fake) Home() string                          { return "" }
func (f fake) Exact() bool                           { return false }
func (f fake) Listed() bool                          { return false }
func (f fake) Search(string, Getter) ([]Item, error) { return f.found, nil }
func (f fake) Catalogue(get Getter) ([]Item, error)  { return nil, nil }

func TestTheRegistry(t *testing.T) {
	var names []string
	for _, p := range Plugins() {
		names = append(names, p.Name())
	}
	if strings.Join(names, " ") != "openscore asap mutopia imslp" {
		t.Errorf("plugins = %v", names)
	}
	if err := Register(fake{}); err == nil || err.Error() != "a source needs a name" {
		t.Errorf("a nameless source: %v", err)
	}
	for name, want := range map[string]struct{ exact, listed bool }{
		"openscore": {true, true}, "asap": {true, true}, "mutopia": {false, true}, "imslp": {false, false}} {
		p, ok := Plugin(name)
		if !ok || p.Exact() != want.exact || p.Listed() != want.listed || p.Title() == "" || p.About() == "" || !strings.HasPrefix(p.Home(), "https://") {
			t.Errorf("%s: %v %+v", name, ok, p)
		}
	}
	if _, ok := Plugin("nosuch"); ok {
		t.Error("found a source nobody registered")
	}
	imslp, _ := Plugin("imslp")
	if items, err := imslp.Catalogue(nil); items != nil || err != nil {
		t.Errorf("a search-only source listed %v, %v", items, err)
	}
}

func TestOpenScoreSongsAreFoundByComposerOrTitleWithoutAccents(t *testing.T) {
	tree := `{"tree": [
		{"path": "scores/Schubert,_Franz/Schwanengesang,_D.957/04_Ständchen/lc5148063.mxl"},
		{"path": "scores/Schubert,_Franz/Schwanengesang,_D.957/04_Ständchen/lc5148063.mscx"},
		{"path": "scores/Hensel,_Fanny/_/Schwanenlied/lc123.mxl"},
		{"path": "README.md"}]}`
	o := NewOpenScore()
	o.now = at(1e9)
	got, err := o.Search("schubert standchen", func(url string) ([]byte, error) {
		if url != openscoreTree {
			t.Errorf("asked %s", url)
		}
		return []byte(tree), nil
	})
	if err != nil || len(got) != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
	want := Item{Source: "openscore", Ref: "lc5148063", Title: "04 Ständchen", Composer: "Franz Schubert",
		Detail: "Schwanengesang, D.957", Instrument: "Voice and piano", Licence: "CC0 (public domain)",
		Formats: map[string]string{"mxl": "https://raw.githubusercontent.com/OpenScore/Lieder/main/scores/Schubert,_Franz/Schwanengesang,_D.957/04_Ständchen/lc5148063.mxl"},
		Page:    "https://github.com/OpenScore/Lieder/tree/main/scores/Schubert,_Franz/Schwanengesang,_D.957/04_Ständchen", Auto: true}
	if !reflect.DeepEqual(got[0], want) {
		t.Errorf("got  %+v\nwant %+v", got[0], want)
	}
	raw, _ := json.Marshal(got[0])
	if strings.Contains(string(raw), "_text") || strings.Contains(string(raw), `"group"`) || strings.Contains(string(raw), `"exact"`) {
		t.Errorf("a search result carries what it shouldn't: %s", raw)
	}
	// the list is kept for a day: no asking again a minute later
	o.now = at(1e9 + 60)
	got, err = o.Search("schwanenlied", func(string) ([]byte, error) { return nil, errors.New("must not ask") })
	if err != nil || len(got) != 1 || got[0].Detail != "" || got[0].Composer != "Fanny Hensel" {
		t.Errorf("got %+v, %v", got, err)
	}
	o.now = at(1e9 + 25*3600)
	if _, err := o.Search("schwanenlied", func(string) ([]byte, error) { return nil, errors.New("github is down") }); err == nil {
		t.Error("a day on, the list is fetched again, and a failure is said")
	}
	if _, err := NewOpenScore().Search("x", func(string) ([]byte, error) { return []byte("<html>"), nil }); err == nil {
		t.Error("a reply that isn't JSON is an error, not an empty list")
	}
}

func TestOpenScoreCatalogueCarriesItsComposersDates(t *testing.T) {
	tree := `{"tree": [{"path": "scores/Schubert,_Franz/_/Der_Erlk%C3%B6nig/lc1.mxl"}, {"path": "scores/Nobody,_Ann/_/Song/lc2.mxl"}]}`
	yaml := "1:\n  name: Franz Schubert\n  born: 1797\n  died: 1828\n"
	get := func(url string) ([]byte, error) {
		if url == openscoreComposers {
			return []byte(yaml), nil
		}
		return []byte(tree), nil
	}
	got, err := NewOpenScore().Catalogue(get)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if got[0].Title != "Der Erlkönig" || got[0].ComposerDates != "1797–1828" || got[0].Group != "Lieder and songs" ||
		got[1].Composer != "Ann Nobody" || got[1].ComposerDates != "" {
		t.Errorf("got %+v", got)
	}
	// no list of composers: the songs still come, undated
	got, err = NewOpenScore().Catalogue(func(url string) ([]byte, error) {
		if url == openscoreComposers {
			return nil, errors.New("404")
		}
		return []byte(tree), nil
	})
	if err != nil || len(got) != 2 || got[0].ComposerDates != "" {
		t.Errorf("got %+v, %v", got, err)
	}
	if _, err := NewOpenScore().Catalogue(func(string) ([]byte, error) { return nil, errors.New("down") }); err == nil {
		t.Error("no list of songs is an error")
	}
}

func TestOpenScoreDates(t *testing.T) {
	yaml := "# header\n123:\n  path: Faisst,_Clara\n  name: Clara Mathilda Faisst\n  gender: Female\n  born: 1872\n  died: 1948\n" +
		"456:\n  name: Somebody Living\n  born: 1990\n789:\n  name: No Dates\n" +
		"900:\n  name: 'Quoted Näme'\r\n  born: \"1800\"\r\n  died: 1850\r\n"
	want := map[string]string{"clara mathilda faisst": "1872–1948", "somebody living": "b. 1990", "quoted name": "1800–1850"}
	if got := OpenScoreDates(yaml); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := OpenScoreDates(""); len(got) != 0 {
		t.Errorf("got %v from nothing", got)
	}
}

func TestURLsWithUmlautsAreEncodedOnce(t *testing.T) {
	u := "https://raw.githubusercontent.com/OpenScore/Lieder/main/scores/Schubert,_Franz/_/Ständchen,_D.889/lc5133353.mxl"
	if got := SafeURL(u); !strings.HasSuffix(got, "/St%C3%A4ndchen,_D.889/lc5133353.mxl") || !strings.HasPrefix(got, "https://raw.githubusercontent.com/OpenScore/") {
		t.Errorf("SafeURL = %s", got)
	}
	if SafeURL(SafeURL(u)) != SafeURL(u) {
		t.Error("encoding twice changed it")
	}
	for in, want := range map[string]string{
		"https://x/a b?q=1&r=é#f":     "https://x/a%20b?q=1&r=%C3%A9#f",
		"https://x/~a/(b)[c]*!$'+;@,": "https://x/~a/(b)[c]*!$'+;@,",
		`https://x/"<>|\^{}` + "`":    "https://x/%22%3C%3E%7C%5C%5E%7B%7D%60",
		"":                            "",
	} {
		if got := SafeURL(in); got != want {
			t.Errorf("SafeURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAsapFoldersBecomeTitlesAndScores(t *testing.T) {
	for _, c := range []struct{ group, leaf, want string }{
		{"Piano_Sonatas", "28-2", "Piano Sonata No. 28: II"},
		{"Fugue", "bwv_846", "Fugue, BWV 846"},
		{"Etudes_op_10", "12", "Etude Op. 10 No. 12"},
		{"Ballades", "1", "Ballade No. 1"},
		{"Kreisleriana", "3", "Kreisleriana No. 3"},
		{"Images_Book_1", "1_Reflets_dans_lEau", "Images Book 1: 1 Reflets dans lEau"},
		{"Hungarian_Rhapsodies", "6", "Hungarian Rhapsody No. 6"},
		{"Piano_Sonatas", "21-1_no_repeat", "Piano Sonata No. 21: I (no repeat)"},
		{"Piano_Sonatas", "8-9", "Piano Sonata No. 8: 9"},
		{"Piano_Sonatas", "8-0", "Piano Sonata No. 8: "},
		{"Piano_Sonatas", "8-99999999999999999999", "Piano Sonata No. 8: 99999999999999999999"},
		{"Scherzos", "31", "Scherzo No. 31"},
		{"Sonata_2", "1st_no_repeat", "Sonata 2: 1st (no repeat)"},
		{"Variations_op._54", "Theme", "Variations Op. 54: Theme"},
		{"", "", ": "},
	} {
		if got := AsapTitle(c.group, c.leaf); got != c.want {
			t.Errorf("AsapTitle(%q, %q) = %q, want %q", c.group, c.leaf, got, c.want)
		}
	}
	got := AsapScores([]string{"Chopin/Ballades/1/xml_score.musicxml", "Chopin/Ballades/1/midi_score.mid",
		"Ravel/Pavane/xml_score.musicxml", "README.md", "xml_score.musicxml", "a/b/c/d/xml_score.musicxml", ""})
	if len(got) != 2 {
		t.Fatalf("%d scores, want 2: %+v", len(got), got)
	}
	a, b := got[0], got[1]
	want := Item{Source: "asap", Ref: "Chopin/Ballades/1", Title: "Ballade No. 1", Composer: "Chopin", Detail: "Ballades",
		Instrument: "Piano", Licence: "CC BY-NC-SA 4.0 (ASAP dataset)",
		Formats: map[string]string{"musicxml": "https://raw.githubusercontent.com/fosfrancesco/asap-dataset/master/Chopin/Ballades/1/xml_score.musicxml"},
		Page:    "https://github.com/fosfrancesco/asap-dataset/tree/master/Chopin/Ballades/1", Auto: true}
	if !reflect.DeepEqual(a, want) {
		t.Errorf("got  %+v\nwant %+v", a, want)
	}
	if b.Title != "Pavane" || b.Detail != "" || b.Composer != "Ravel" || b.Ref != "Ravel/Pavane" {
		t.Errorf("got %+v", b)
	}
}

func TestAsapIsSearchedInItsKeptList(t *testing.T) {
	tree := `{"tree": [{"path": "Chopin/Etudes_op_10/12/xml_score.musicxml"}, {"path": "Bach/Fugue/bwv_846/xml_score.musicxml"}]}`
	a := NewAsap()
	a.now = at(1e9)
	asked := 0
	get := func(string) ([]byte, error) { asked++; return []byte(tree), nil }
	got, err := a.Search("chopin étude", get)
	if err != nil || len(got) != 1 || got[0].Title != "Etude Op. 10 No. 12" {
		t.Errorf("got %+v, %v", got, err)
	}
	all, err := a.Catalogue(get)
	if err != nil || len(all) != 2 || asked != 1 {
		t.Errorf("got %d scores after %d requests, %v", len(all), asked, err)
	}
	if _, err := NewAsap().Catalogue(func(string) ([]byte, error) { return nil, errors.New("down") }); err == nil {
		t.Error("a source that is down says so")
	}
}

func TestMutopiaIsListedPageByPageAndOnlyWhatAPianoPlays(t *testing.T) {
	table := func(title, who, ref, style string) string {
		cells := []string{title, "by F. Chopin (1810–1849)", "Op. 9", "", "for " + who, "", style, "", "", "Public Domain"}
		return `<table class="table-bordered result-table"><td>` + strings.Join(cells, "</td><td>") + `</td>` +
			`<td><a href="piece-info.cgi?id=` + ref + `">More</a>` +
			`<a href="https://www.mutopiaproject.org/ftp/x/` + ref + `-a4.pdf">A4</a></td></table>`
	}
	pages := []string{
		table("Nocturne", "Piano", "1", "Romantic") + table("Trio", "Piano, Violin, Cello", "2", "Romantic"),
		table("Song", "Voice, Piano", "3", "Romantic") + table("Nocturne", "Piano", "1", "Romantic") + table("Rag", "Piano", "4", "Jazz"),
		"",
	}
	var asked []string
	slept := 0
	m := NewMutopia()
	m.sleep = func(d time.Duration) {
		if d != time.Second {
			t.Errorf("paused %v between pages", d)
		}
		slept++
	}
	got, err := m.Catalogue(func(url string) ([]byte, error) {
		asked = append(asked, url)
		return []byte(pages[len(asked)-1]), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	type row struct{ ref, group, era string }
	var rows []row
	for _, i := range got {
		rows = append(rows, row{i.Ref, i.Group, i.Era})
	}
	if want := []row{{"1", "", "romantic"}, {"3", "Lieder and songs", "romantic"}, {"4", "", ""}}; !reflect.DeepEqual(rows, want) {
		t.Errorf("got %v, want %v", rows, want)
	}
	if len(asked) != 3 || asked[0] != mutopiaURL+"?Instrument=Piano&startat=0" || !strings.Contains(asked[1], "startat=10") || slept != 2 {
		t.Errorf("asked %v, slept %d", asked, slept)
	}
	if _, err := NewMutopia().Catalogue(func(string) ([]byte, error) { return nil, errors.New("down") }); err == nil {
		t.Error("a source that is down says so, rather than listing nothing")
	}
}

func TestItemsKeepTheFieldNamesThePageReads(t *testing.T) {
	raw, _ := json.Marshal(Item{Source: "imslp", Ref: "r", Formats: map[string]string{}})
	want := `{"source":"imslp","ref":"r","title":"","composer":"","composer_dates":null,"detail":"","instrument":"","licence":"","formats":{},"page":"","auto":false}`
	if string(raw) != want {
		t.Errorf("got  %s\nwant %s", raw, want)
	}
	raw, _ = json.Marshal(Item{ComposerDates: "1810–1849", Group: "g", Style: "s", Era: "romantic"})
	for _, k := range []string{`"composer_dates":"1810–1849"`, `"group":"g"`, `"style":"s"`, `"era":"romantic"`} {
		if !strings.Contains(string(raw), k) {
			t.Errorf("%s is missing from %s", k, raw)
		}
	}
	// what Python wrote loads: null dates, null era, formats of any kind
	var it Item
	old := `{"source": "mutopia", "ref": "9", "composer_dates": null, "era": null, "formats": {"pdf": "u"}, "auto": true, "exact": false}`
	if err := json.Unmarshal([]byte(old), &it); err != nil || it.ComposerDates != "" || it.Era != "" || it.Formats["pdf"] != "u" || !it.Auto {
		t.Errorf("got %+v, %v", it, err)
	}
}

func TestGetSaysWhoIsAskingAndRefusesAnError(t *testing.T) {
	var path, agent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, agent = r.URL.EscapedPath(), r.Header.Get("User-Agent")
		if strings.HasPrefix(r.URL.Path, "/missing") {
			http.Error(w, "no", http.StatusNotFound)
			return
		}
		w.Write([]byte("the score"))
	}))
	defer srv.Close()
	body, err := Get(srv.URL + "/Ständchen,_D.889/a b.mxl")
	if err != nil || string(body) != "the score" {
		t.Fatalf("got %q, %v", body, err)
	}
	if path != "/St%C3%A4ndchen,_D.889/a%20b.mxl" || agent != UserAgent {
		t.Errorf("asked for %q as %q", path, agent)
	}
	if _, err := Get(srv.URL + "/missing"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("a 404 gave %v", err)
	}
	if _, err := Get("not a url"); err == nil {
		t.Error("no error for no URL")
	}
}
