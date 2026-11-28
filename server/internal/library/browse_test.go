package library

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// A catalogue with what browsing needs: composers with their dates and eras, pianists with rolls.
const shelved = `{"version": 2, "composers": [
 {"name": "Johann Sebastian Bach", "slug": "bach-js", "short": "Bach", "first": "Johann Sebastian",
  "sort": "bach johann sebastian", "born": 1685, "died": 1750, "era": "baroque", "works": [
  {"id": "file-id-000001", "title": "Prelude", "movement": "I. Allegro", "duration": 61.5},
  {"id": "file-id-000002", "title": "Fugue", "performer": "bauer", "roll": "Duo-Art", "duration": 90},
  {"id": "not-a-recording", "title": "Elsewhere"}]},
 {"name": "Ernest Lee", "slug": "lee", "short": "Lee", "first": "Ernest", "sort": "lee ernest",
  "born": null, "died": null, "era": null, "works": [
  {"id": "file-id-000003", "title": "Legend", "performer": "hess", "duration": null}]},
 {"name": "Unknown composer", "slug": "unknown", "short": "Unknown", "first": "", "sort": "~unknown",
  "born": null, "died": null, "era": null, "works": []}],
 "pianists": [
  {"name": "Myra Hess", "slug": "hess", "short": "Hess", "born": 1890, "died": 1965, "works": ["file-id-000003"]},
  {"name": "Harold Bauer", "slug": "bauer", "short": "Bauer", "born": 1873, "died": 1951,
   "works": ["file-id-000002", "file-id-000003", "file-id-999999"]}]}`

func shelvedLibrary(t *testing.T) *Library {
	t.Helper()
	dir := t.TempDir()
	publish(t, dir, shelved, "file-id-000001", "file-id-000002", "file-id-000003")
	l := Open(dir)
	if err := l.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	return l
}

func TestComposersAreListedAsTheCatalogueOrdersThemWithTheirCounts(t *testing.T) {
	cs := shelvedLibrary(t).Composers()
	if len(cs) != 3 {
		t.Fatalf("%d composers", len(cs))
	}
	raw, _ := json.Marshal(cs[0])
	var got map[string]any
	_ = json.Unmarshal(raw, &got)
	want := map[string]any{"name": "Johann Sebastian Bach", "slug": "bach-js", "short": "Bach",
		"first": "Johann Sebastian", "sort": "bach johann sebastian", "born": 1685.0, "died": 1750.0,
		"era": "baroque", "works": 2.0} // the work that is no recording of this library is not counted
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	raw, _ = json.Marshal(cs[1])
	got = nil
	_ = json.Unmarshal(raw, &got)
	if got["born"] != nil || got["era"] != nil || got["works"] != 1.0 || cs[2].Slug != "unknown" {
		t.Fatalf("a composer nobody has dates for: %v; last: %v", got, cs[2])
	}
}

func TestWorksOfAComposerInTheCataloguesOrder(t *testing.T) {
	l := shelvedLibrary(t)
	ws, err := l.WorksOf("bach-js")
	if err != nil || len(ws) != 2 || ws[0].Title != "Prelude" || ws[1].Title != "Fugue" {
		t.Fatalf("%v %v", ws, err)
	}
	if ws[0].Movement != "I. Allegro" || ws[1].Performer != "Harold Bauer" || ws[1].PerformerShort != "Bauer" ||
		ws[1].ComposerShort != "Bach" || ws[1].ComposerSlug != "bach-js" {
		t.Fatalf("%+v", ws)
	}
	if _, err := l.WorksOf("nobody"); err == nil || err.Error() != `no such composer "nobody"` {
		t.Fatalf("%v", err)
	}
	if ws, err := l.WorksOf("unknown"); err != nil || ws == nil || len(ws) != 0 {
		t.Fatalf("a composer with nothing: %v %v", ws, err)
	}
}

func TestPianistsMostRollsFirstAndTheirWorks(t *testing.T) {
	l := shelvedLibrary(t)
	ps := l.Pianists()
	if len(ps) != 2 || ps[0].Slug != "bauer" || ps[0].Works != 2 || ps[1].Slug != "hess" || ps[1].Works != 1 {
		t.Fatalf("%+v", ps) // (the roll the catalogue no longer has is not counted)
	}
	if ps[0].Name != "Harold Bauer" || ps[0].Short != "Bauer" || *ps[0].Born != 1873 || *ps[0].Died != 1951 {
		t.Fatalf("%+v", ps[0])
	}
	ws, err := l.PianistWorks("bauer")
	if err != nil || len(ws) != 2 || ws[0].ID != "file-id-000002" || ws[1].ComposerShort != "Lee" {
		t.Fatalf("%v %v", ws, err)
	}
	if _, err := l.PianistWorks("nobody"); err == nil || err.Error() != `no such pianist "nobody"` {
		t.Fatalf("%v", err)
	}
}

func TestEverythingIsByComposerThenTitle(t *testing.T) {
	var got []string
	for _, w := range shelvedLibrary(t).Works() {
		got = append(got, w.ComposerShort+": "+w.Title)
	}
	if want := []string{"Lee: Legend", "Bach: Fugue", "Bach: Prelude"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got) // by the composer's full name, as pianod had it: Ernest Lee before Johann Sebastian Bach
	}
}

func TestAnOldCatalogueWithoutPianistsOrDatesStillBrowses(t *testing.T) {
	l, _ := tinyLibrary(t)
	cs := l.Composers()
	if len(cs) != 2 || cs[0].Slug != "albeniz" || cs[0].Works != 2 || *cs[0].Born != 1860 || cs[0].Died != nil || cs[1].Works != 2 {
		t.Fatalf("%+v", cs)
	}
	if ps := l.Pianists(); len(ps) != 1 || ps[0].Works != 1 || ps[0].Short != "" {
		t.Fatalf("%+v", ps)
	}
}

// The library as it is published on this machine, when it is here: every list holds together.
func TestTheRealLibraryBrowses(t *testing.T) {
	const dir = "/var/www/piano.fam-mart.in"
	if _, err := os.Stat(dir + "/library.json"); err != nil {
		t.Skip("no published library on this machine")
	}
	l := Open(dir)
	if err := l.Reload(); err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, c := range l.Composers() {
		ws, err := l.WorksOf(c.Slug)
		if err != nil || len(ws) != c.Works || c.Short == "" {
			t.Fatalf("%s: %d works listed, %d counted, %v", c.Slug, len(ws), c.Works, err)
		}
		total += len(ws)
	}
	if total != l.Count() || total != len(l.Works()) {
		t.Fatalf("%d works under composers, %d in the library", total, l.Count())
	}
	ps := l.Pianists()
	for i, p := range ps {
		ws, err := l.PianistWorks(p.Slug)
		if err != nil || len(ws) != p.Works || p.Works == 0 || (i > 0 && ps[i-1].Works < p.Works) {
			t.Fatalf("%s: %d %d %v", p.Slug, len(ws), p.Works, err)
		}
		for _, w := range ws {
			if w.Performer != p.Name || w.PerformerShort != p.Short {
				t.Fatalf("%s plays %s, which says %q", p.Slug, w.ID, w.Performer)
			}
		}
	}
}
