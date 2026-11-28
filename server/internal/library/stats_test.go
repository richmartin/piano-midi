package library

import (
	"testing"
)

const measured = `{"version": 2, "composers": [
 {"name": "Frédéric Chopin", "slug": "chopin", "short": "Chopin", "born": 1810, "died": 1849, "era": "romantic", "works": [
  {"id": "file-id-000001", "title": "Prelude, Op. 28 No. 4", "duration": 130,
   "stats": {"npm": 80, "notes": 173, "vel": 40.5, "pitch": 52, "low": 32, "high": 72, "pedal": 0.5, "poly": 1.5,
             "key": "E minor", "keyfit": 0.9, "something_new": [1, 2]}},
  {"id": "file-id-000002", "title": "Not measured yet"},
  {"id": "file-id-000003", "title": "Measured oddly", "stats": {"npm": "fast", "key": 7, "vel": null, "high": 96}},
  {"id": "file-id-000004", "title": "Not measurements at all", "stats": "soon"}]}],
 "pianists": []}`

func TestAWorkCarriesItsMeasurements(t *testing.T) {
	dir := t.TempDir()
	publish(t, dir, measured, "file-id-000001")
	l := Open(dir)
	if err := l.Reload(); err != nil {
		t.Fatal(err) // measurements of a shape nobody expected never stop the catalogue being read
	}
	w, found := l.Work("file-id-000001")
	if !found || w.Stats == nil {
		t.Fatalf("the work: %+v", w)
	}
	s := w.Stats
	if *s.NPM != 80 || *s.Notes != 173 || *s.Vel != 40.5 || *s.Pitch != 52 || *s.Low != 32 || *s.High != 72 ||
		*s.Pedal != 0.5 || *s.Poly != 1.5 || s.Key != "E minor" || *s.Keyfit != 0.9 {
		t.Fatalf("its measurements: %+v", s)
	}
	byID := map[string]Work{}
	for _, w := range l.Works() {
		byID[w.ID] = w
	}
	if byID["file-id-000002"].Stats != nil {
		t.Fatal("a work that was never measured has measurements")
	}
	odd := byID["file-id-000003"].Stats
	if odd == nil || odd.NPM != nil || odd.Vel != nil || odd.Key != "" || *odd.High != 96 {
		t.Fatalf("what could be read of odd measurements: %+v", odd)
	}
	if byID["file-id-000004"].Stats != nil {
		t.Fatal("measurements that are no object count as none")
	}
}
