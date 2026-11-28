package library

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// A library.json as the librarian publishes it, cut down to two composers.
const tiny = `{"version": 2, "composers": [
 {"name": "Isaac Albéniz", "slug": "albeniz", "short": "Albéniz", "born": 1860, "works": [
  {"id": "file-id-000009", "title": "Aragón", "url": "/midi-files/file-id-000009.mid",
   "movement": null, "performer": null, "duration": 215.2, "stats": {"notes": 3167}},
  {"id": "file-id-000030", "title": "Córdoba, Op. 232 No. 4", "url": "/midi-files/file-id-000030.mid",
   "duration": null}]},
 {"name": "John Ireland", "slug": "ireland", "short": "Ireland", "works": [
  {"id": "file-id-000123", "title": "Ragamuffin", "url": "/midi-files/file-id-000123.mid", "duration": 104.2},
  {"id": "file-id-000777", "title": "Listed, but its file never arrived", "url": "/midi-files/file-id-000777.mid"},
  {"id": "../../etc/passwd", "title": "Not ours", "url": "/midi-files/../../etc/passwd"},
  {"id": "file-id-12x", "title": "Not an id", "url": "/midi-files/file-id-12x.mid"},
  {"id": "outside", "title": "Outside", "url": "/outside.mid"}]}],
 "pianists": [{"name": "Harold Bauer", "slug": "bauer", "works": ["file-id-000009"]}]}`

// publish writes a library into dir: the catalogue, and a file for each id given.
func publish(t *testing.T, dir, catalogue string, ids ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "midi-files"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if err := os.WriteFile(filepath.Join(dir, "midi-files", id+".mid"), []byte("MThd"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "library.json"), []byte(catalogue), 0o644); err != nil {
		t.Fatal(err)
	}
}

func tinyLibrary(t *testing.T) (*Library, string) {
	t.Helper()
	dir := t.TempDir()
	publish(t, dir, tiny, "file-id-000009", "file-id-000030", "file-id-000123")
	// Files a careless lookup could be talked into: beside the library, and under an odd name.
	os.WriteFile(filepath.Join(dir, "outside.mid"), []byte("MThd"), 0o644)
	os.WriteFile(filepath.Join(dir, "midi-files", "file-id-12x.mid"), []byte("MThd"), 0o644)
	l := Open(dir)
	if err := l.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	return l, dir
}

func TestAWorkIsFoundWithItsComposerAndFile(t *testing.T) {
	l, dir := tinyLibrary(t)
	w, ok := l.Work("file-id-000009")
	if !ok {
		t.Fatal("file-id-000009 not found")
	}
	want := Work{ID: "file-id-000009", Title: "Aragón", Composer: "Isaac Albéniz", Duration: 215.2,
		Path: filepath.Join(dir, "midi-files", "file-id-000009.mid"), ComposerShort: "Albéniz", ComposerSlug: "albeniz",
		Stats: w.Stats} // a pointer, so never equal to another: the measurements have a test of their own (stats_test.go)
	if w != want {
		t.Errorf("got %+v\nwant %+v", w, want)
	}
	if !filepath.IsAbs(w.Path) {
		t.Errorf("path %q is not absolute", w.Path)
	}
	if w, ok := l.Work("file-id-000123"); !ok || w.Composer != "John Ireland" || w.Title != "Ragamuffin" {
		t.Errorf("file-id-000123: %+v, %v", w, ok)
	}
	// A work the librarian has not measured has no length yet; it is still a work.
	if w, ok := l.Work("file-id-000030"); !ok || w.Duration != 0 {
		t.Errorf("file-id-000030: %+v, %v", w, ok)
	}
}

func TestWhatIsNotAWorkIsNotFound(t *testing.T) {
	l, _ := tinyLibrary(t)
	for _, id := range []string{
		"", "file-id-", "file-id-000999", // no such work
		"file-id-000777",         // in the catalogue, its file missing
		"file-id-12x", "outside", // in the catalogue, with a file, but not an id
		"../../etc/passwd", "../outside", // in the catalogue or not, never a way out
		"file-id-000009.mid", "FILE-ID-000009", // near misses
		"file-id-000009/../file-id-000030", "file-id-000009\x00", " file-id-000009",
		"midi-files/file-id-000009", "recording:x.mid",
	} {
		if w, ok := l.Work(id); ok {
			t.Errorf("Work(%q) found %+v", id, w)
		}
	}
}

func TestAFileThatGoesMissingIsNoLongerFound(t *testing.T) {
	l, dir := tinyLibrary(t)
	w, ok := l.Work("file-id-000123")
	if !ok {
		t.Fatal("not found to begin with")
	}
	if err := os.Remove(w.Path); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.Work("file-id-000123"); ok {
		t.Error("found, though its file is gone")
	}
	// A directory of that name is not a recording either.
	os.Mkdir(filepath.Join(dir, "midi-files", "file-id-000123.mid"), 0o755)
	if _, ok := l.Work("file-id-000123"); ok {
		t.Error("found, though its file is a directory")
	}
}

func TestCountIsTheWorksOfTheCatalogue(t *testing.T) {
	l, _ := tinyLibrary(t)
	// The three with files and the one whose file is yet to arrive; not the three with bad ids.
	if n := l.Count(); n != 4 {
		t.Errorf("Count() = %d, want 4", n)
	}
}

func TestJSONPath(t *testing.T) {
	l, dir := tinyLibrary(t)
	if got, want := l.JSONPath(), filepath.Join(dir, "library.json"); got != want {
		t.Errorf("JSONPath() = %q, want %q", got, want)
	}
}

func TestARelativeDirectoryStillGivesAbsolutePaths(t *testing.T) {
	dir := t.TempDir()
	publish(t, dir, tiny, "file-id-000009")
	t.Chdir(filepath.Dir(dir))
	l := Open(filepath.Base(dir))
	w, ok := l.Work("file-id-000009")
	if !ok || !filepath.IsAbs(w.Path) || !filepath.IsAbs(l.JSONPath()) {
		t.Errorf("work %+v (%v), json %q", w, ok, l.JSONPath())
	}
}

func TestOpenReadsTheCatalogueWithoutBeingAsked(t *testing.T) {
	dir := t.TempDir()
	publish(t, dir, tiny, "file-id-000009")
	if _, ok := Open(dir).Work("file-id-000009"); !ok {
		t.Error("a library just opened does not know its works")
	}
}

func TestALibraryWithNoCatalogueIsEmptyAndSaysWhy(t *testing.T) {
	l := Open(t.TempDir())
	if l.Count() != 0 {
		t.Errorf("Count() = %d", l.Count())
	}
	if _, ok := l.Work("file-id-000009"); ok {
		t.Error("found a work in an empty library")
	}
	err := l.Reload()
	if err == nil || !strings.Contains(err.Error(), "library.json") {
		t.Errorf("Reload() = %v, want an error naming library.json", err)
	}
}

func TestReloadPicksUpANewCatalogue(t *testing.T) {
	l, dir := tinyLibrary(t)
	next := `{"version": 2, "composers": [{"name": "Erik Satie", "works": [
	  {"id": "file-id-000500", "title": "Gymnopédie No. 1", "duration": 180}]}]}`
	publish(t, dir, next, "file-id-000500")
	later(t, dir)
	if err := l.Reload(); err != nil {
		t.Fatal(err)
	}
	if w, ok := l.Work("file-id-000500"); !ok || w.Composer != "Erik Satie" || w.Duration != 180 {
		t.Errorf("the new work: %+v, %v", w, ok)
	}
	if _, ok := l.Work("file-id-000009"); ok {
		t.Error("a work the catalogue dropped is still found")
	}
	if l.Count() != 1 {
		t.Errorf("Count() = %d, want 1", l.Count())
	}
}

// later moves library.json's modification time on, as a real republish some time after would;
// two writes within one tick of a coarse filesystem clock would otherwise look like no change.
func later(t *testing.T, dir string) {
	t.Helper()
	when := time.Now().Add(time.Minute)
	if err := os.Chtimes(filepath.Join(dir, "library.json"), when, when); err != nil {
		t.Fatal(err)
	}
}

func TestReloadDoesNotReadAnUnchangedFile(t *testing.T) {
	l, dir := tinyLibrary(t)
	path := filepath.Join(dir, "library.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Different contents of the same size under the same modification time: were Reload to read
	// the file again it would find the renamed composer.
	changed := strings.Replace(tiny, "John Ireland", "Jack Ireland", 1)
	if err := os.WriteFile(path, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := l.Reload(); err != nil {
		t.Fatal(err)
	}
	if w, _ := l.Work("file-id-000123"); w.Composer != "John Ireland" {
		t.Errorf("composer %q: the unchanged file was read again", w.Composer)
	}
}

func TestABadCatalogueIsRefusedAndTheOldOneKept(t *testing.T) {
	bad := map[string]string{
		"not JSON":             `{"version": 2, "composers": [`,
		"an old version":       `{"version": 1, "composers": []}`,
		"no version":           `{"composers": []}`,
		"no composers":         `{"version": 2}`,
		"composers not a list": `{"version": 2, "composers": {"name": "x"}}`,
		"a nameless composer":  `{"version": 2, "composers": [{"works": [{"id": "file-id-000001", "title": "x"}]}]}`,
		"an untitled work":     `{"version": 2, "composers": [{"name": "x", "works": [{"id": "file-id-000001"}]}]}`,
		"a work with no id":    `{"version": 2, "composers": [{"name": "x", "works": [{"title": "x"}]}]}`,
	}
	for what, catalogue := range bad {
		l, dir := tinyLibrary(t)
		publish(t, dir, catalogue)
		later(t, dir)
		err := l.Reload()
		if err == nil {
			t.Errorf("%s: Reload accepted it", what)
			continue
		}
		if !strings.Contains(err.Error(), "library.json") {
			t.Errorf("%s: error %q does not say which file", what, err)
		}
		if _, ok := l.Work("file-id-000009"); !ok || l.Count() != 4 {
			t.Errorf("%s: the catalogue that was there is gone", what)
		}
		// Still bad the next time it is looked at: the error is not forgotten after one telling.
		if err := l.Reload(); err == nil {
			t.Errorf("%s: a second Reload said all was well", what)
		}
	}
}

func TestLookupsAndReloadsAtOnce(t *testing.T) {
	l, dir := tinyLibrary(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				l.Work("file-id-000009")
				l.Count()
				if err := l.Reload(); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	for j := 0; j < 20; j++ {
		when := time.Now().Add(time.Duration(j+1) * time.Minute)
		os.Chtimes(filepath.Join(dir, "library.json"), when, when)
	}
	wg.Wait()
}

// The published library on murdoch, when this runs there.
func TestTheRealLibrary(t *testing.T) {
	const dir = "/var/www/piano.fam-mart.in"
	if _, err := os.Stat(filepath.Join(dir, "library.json")); err != nil {
		t.Skipf("no library at %s", dir)
	}
	l := Open(dir)
	if err := l.Reload(); err != nil {
		t.Fatal(err)
	}
	// 799 works when this was written (2026-11-28).
	if n := l.Count(); n <= 700 {
		t.Errorf("Count() = %d, want the whole library (over 700)", n)
	}
	for _, id := range []string{"file-id-000009", "file-id-000030", "file-id-000092"} {
		w, ok := l.Work(id)
		if !ok {
			t.Errorf("%s not found", id)
			continue
		}
		if w.Title == "" || w.Composer != "Isaac Albéniz" || w.Duration <= 0 {
			t.Errorf("%s: %+v", id, w)
		}
		if info, err := os.Stat(w.Path); err != nil || !info.Mode().IsRegular() {
			t.Errorf("%s: %s is not a file (%v)", id, w.Path, err)
		}
		if filepath.Dir(w.Path) != filepath.Join(dir, "midi-files") {
			t.Errorf("%s: %s is outside the library", id, w.Path)
		}
	}
}
