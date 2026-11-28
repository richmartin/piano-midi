package library

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCollectionsAreMadeByRuleAndAWorkKnowsItsPianist(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "midi-files"), 0o755)
	for _, id := range []string{"file-id-000001", "file-id-000002", "file-id-000003"} {
		_ = os.WriteFile(filepath.Join(dir, "midi-files", id+".mid"), []byte("MThd"), 0o644)
	}
	_ = os.WriteFile(filepath.Join(dir, "library.json"), []byte(`{"version":2,"pianists":[{"name":"Alexander Siloti","slug":"siloti"}],
	 "composers":[{"name":"Frédéric Chopin","short":"Chopin","slug":"chopin","works":[
	   {"id":"file-id-000001","title":"Nocturne in E-flat","duration":250,"original":"Nocturne Op.9 No.2"},
	   {"id":"file-id-000002","title":"Étude","movement":"No. 3","duration":100,"performer":"siloti","roll":"Duo-Art","original":"Etude Op.10/3 (Chopin), Siloti DA"}]},
	  {"name":"Unknown composer","slug":"unknown","works":[{"id":"file-id-000003","title":"The Entertainer Rag","duration":700}]}]}`), 0o644)
	l := Open(dir)
	if err := l.Reload(); err != nil {
		t.Fatal(err)
	}
	w, _ := l.Work("file-id-000002")
	if w.Performer != "Alexander Siloti" || w.Roll != "Duo-Art" || w.Movement != "No. 3" || w.ComposerShort != "Chopin" {
		t.Fatalf("%+v", w)
	}
	got := map[string]int{}
	for _, s := range l.Collections() {
		got[s.Slug] = s.Count
	}
	want := map[string]int{"short": 1, "quiet": 1, "dances": 1, "showpieces": 1, "rolls": 1, "long": 1}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s: got %v want %v", k, got, want)
		}
	}
	if _, err := l.Collection("jazz"); err == nil {
		t.Fatal("an unknown collection was accepted")
	}
	if c, p := l.People(); c != 1 || p != 1 {
		t.Fatalf("people %d %d", c, p)
	}
	if ids := l.All(); len(ids) != 3 || ids[0] != "file-id-000001" {
		t.Fatalf("%v", ids)
	}
}
