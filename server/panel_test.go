package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"piano/internal/catalogue"
	"piano/internal/hub"
	"piano/internal/library"
	"piano/internal/scores"
)

// A small library as the librarian publishes it: two composers, one pianist, a sonata.
const panelLibrary = `{"version": 2, "composers": [
 {"name": "Johann Sebastian Bach", "slug": "bach-js", "short": "Bach", "first": "Johann Sebastian",
  "sort": "bach johann sebastian", "born": 1685, "died": 1750, "era": "baroque", "works": [
  {"id": "file-id-000001", "title": "Prelude", "movement": "I. Allegro", "duration": 61.5},
  {"id": "file-id-000002", "title": "Fugue", "duration": null}]},
 {"name": "Frédéric Chopin", "slug": "chopin", "short": "Chopin", "first": "Frédéric",
  "sort": "chopin frederic", "born": 1810, "died": 1849, "era": "romantic", "works": [
  {"id": "file-id-000003", "title": "Sonata No. 2", "performer": "bauer", "roll": "Duo-Art", "duration": 700}]}],
 "pianists": [{"name": "Harold Bauer", "slug": "bauer", "short": "Bauer", "born": 1873, "died": 1951,
  "works": ["file-id-000003"]}]}`

// panelSite is site() with a real library over a temporary directory, real scores and favourites,
// and the grand connected: what the panel's commands act on. It returns the grand's commands.
func panelSite(t *testing.T) (*Server, string, func() map[string]any) {
	t.Helper()
	s, base := site(t)
	dir := t.TempDir()
	lib := filepath.Join(dir, "library")
	if err := os.MkdirAll(filepath.Join(lib, "midi-files"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"file-id-000001", "file-id-000002", "file-id-000003"} {
		if err := os.WriteFile(filepath.Join(lib, "midi-files", id+".mid"), []byte("MThd"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(lib, "library.json"), []byte(panelLibrary), 0o644); err != nil {
		t.Fatal(err)
	}
	// (the handlers read these when a request comes, so the server site() made can be given them now)
	s.lib = library.Open(lib)
	s.favs = &favourites{dir: filepath.Join(dir, "favourites")}
	s.scores = scores.New(filepath.Join(dir, "data"), nil)
	s.scores.Canonical = catalogue.Canonical
	s.scores.MidiDuration = func([]byte) (float64, error) { return 42, nil }
	ps := &pieces{lib: s.lib, scores: s.scores}
	s.pieces = ps
	s.hub = hub.New(ps.Piece, time.Now)
	cmds := stream(t, base, deviceUser, "/api/device/stream?device=grand&kind=grand")
	if c := cmds(); c["cmd"] != "hello" {
		t.Fatalf("%v", c)
	}
	return s, base, cmds
}

// panel sends a command as pianod forwards it and wants it to have worked.
func panel(t *testing.T, base, cmd, body string) map[string]any {
	t.Helper()
	code, r := call(t, base, deviceUser, "POST", "/api/panel/"+cmd, body)
	if code != 200 || r["ok"] != true {
		t.Fatalf("%s %s: %d %v", cmd, body, code, r)
	}
	return r
}

// refused sends a command that must fail with this status, its reason holding these words.
func refused(t *testing.T, base, user, cmd, body string, status int, words string) {
	t.Helper()
	code, r := call(t, base, user, "POST", "/api/panel/"+cmd, body)
	reason, _ := r["error"].(string)
	if code != status || r["ok"] != false || !strings.Contains(reason, words) {
		t.Errorf("%s %s as %s: %d %v, want %d %q", cmd, body, user, code, r, status, words)
	}
}

func titles(works any) []string {
	out := []string{}
	for _, w := range works.([]any) {
		out = append(out, w.(map[string]any)["title"].(string))
	}
	return out
}

func addScore(t *testing.T, s *Server, title, composer string) string {
	t.Helper()
	rec, err := s.scores.AddReady(scores.Handoff{Title: title, Composer: composer,
		Source: scores.HandoffSource{Kind: "saxy", Ref: "saxy:" + title}}, []byte("MThd"), nil)
	if err != nil {
		t.Fatal(err)
	}
	return rec.ID
}

func TestThePanelsCommandsAreForThePianoAlone(t *testing.T) {
	_, base, _ := panelSite(t)
	refused(t, base, "anna", "composers", `{}`, 403, "only the piano")
	refused(t, base, "anna", "play", `{"all":true}`, 403, "only the piano")
	refused(t, base, appUser, "composers", `{}`, 403, "handing over a performance")
	refused(t, base, deviceUser, "frobnicate", `{}`, 404, `unknown panel command "frobnicate" (there are: collection, composers, fav`)
	// what is about the instrument or the Pi is answered there, and the reason says so
	for _, cmd := range []string{"volume", "mode", "perf_record", "calibrate", "net", "wifi_join", "sync", "panic", "status", "log"} {
		refused(t, base, deviceUser, cmd, `{}`, 404, "pianod answers it itself")
	}
}

func TestBrowse(t *testing.T) { // pianod: test_browse
	_, base, _ := panelSite(t)
	cs := panel(t, base, "composers", `{}`)["composers"].([]any)
	want := map[string]any{"name": "Johann Sebastian Bach", "slug": "bach-js", "short": "Bach", "first": "Johann Sebastian",
		"sort": "bach johann sebastian", "born": 1685.0, "died": 1750.0, "era": "baroque", "works": 2.0}
	if len(cs) != 2 || !reflect.DeepEqual(cs[0], want) {
		t.Fatalf("%v", cs)
	}
	r := panel(t, base, "works", `{"slug":"bach-js"}`)
	if _, paged := r["next"]; paged {
		t.Fatalf("a list asked for whole came with a next: %v", r)
	}
	works := r["works"].([]any)
	// a work as a list shows it: no composer (the list is theirs), its pianist only if it is a roll
	if !reflect.DeepEqual(works[0], map[string]any{"id": "file-id-000001", "title": "Prelude", "movement": "I. Allegro",
		"performer": nil, "duration": 61.5}) {
		t.Fatalf("%v", works[0])
	}
	if !reflect.DeepEqual(works[1], map[string]any{"id": "file-id-000002", "title": "Fugue", "movement": nil,
		"performer": nil, "duration": nil}) {
		t.Fatalf("%v", works[1])
	}
	ps := panel(t, base, "pianists", `{}`)["pianists"].([]any)
	if !reflect.DeepEqual(ps, []any{map[string]any{"name": "Harold Bauer", "slug": "bauer", "short": "Bauer",
		"born": 1873.0, "died": 1951.0, "works": 1.0}}) {
		t.Fatalf("%v", ps)
	}
	pw := panel(t, base, "pianist_works", `{"slug":"bauer"}`)["works"].([]any)
	if !reflect.DeepEqual(pw, []any{map[string]any{"id": "file-id-000003", "title": "Sonata No. 2", "movement": nil,
		"performer": "Bauer", "duration": 700.0, "composer": "Chopin"}}) {
		t.Fatalf("%v", pw)
	}
	col := panel(t, base, "collection", `{"slug":"sonatas"}`)["works"].([]any)
	if len(col) != 1 || col[0].(map[string]any)["composer"] != "Chopin" {
		t.Fatalf("%v", col)
	}
	sh := panel(t, base, "shelves", `{}`)
	if sh["composers"] != 2.0 || sh["pianists"] != 1.0 || sh["favourites"] != 0.0 || sh["takes"] != 0.0 ||
		!reflect.DeepEqual(sh["collections"].([]any)[0], map[string]any{"slug": "short", "name": "Short pieces", "count": 1.0}) {
		t.Fatalf("%v", sh)
	}
	// the takes recorded at the piano are kept on the Pi: the server has none
	if r := panel(t, base, "recordings", `{"offset":0,"compact":1}`); len(r["works"].([]any)) != 0 || r["next"] != nil {
		t.Fatalf("%v", r)
	}
	refused(t, base, deviceUser, "works", `{"slug":"nobody"}`, 400, `no such composer "nobody"`)
	refused(t, base, deviceUser, "pianist_works", `{"slug":"nobody"}`, 400, `no such pianist "nobody"`)
	refused(t, base, deviceUser, "collection", `{"slug":"nothing"}`, 400, `no such collection "nothing"`)
	refused(t, base, deviceUser, "works", `{}`, 400, "slug is required")
	refused(t, base, deviceUser, "pianist_works", `{}`, 400, "slug is required")
	refused(t, base, deviceUser, "collection", `{}`, 400, "slug is required")
	refused(t, base, deviceUser, "works", `{"slug":"bach-js","offset":-1}`, 400, "offset")
}

func TestUnknownFieldsAreRefusedByName(t *testing.T) {
	_, base, _ := panelSite(t)
	refused(t, base, deviceUser, "composers", `{"compat":1}`, 400, `unknown field "compat" (this takes compact, offset, rid)`)
	refused(t, base, deviceUser, "works", `{"composer":"bach-js"}`, 400, `unknown field "composer" (this takes compact, offset, rid, slug)`)
	refused(t, base, deviceUser, "play", `{"ids":["file-id-000001"],"shuffel":true}`, 400, `unknown field "shuffel" (this takes all, ids, pianist, rid, shuffle, slug)`)
	refused(t, base, deviceUser, "fav", `{"work":"file-id-000001"}`, 400, `unknown field "work" (this takes id, rid)`)
	refused(t, base, deviceUser, "toggle", `{"target":"tab-1"}`, 400, `unknown field "target" (this takes rid)`)
	refused(t, base, deviceUser, "seek", `{"pos":3}`, 400, `unknown field "pos" (this takes rid, t)`)
	refused(t, base, deviceUser, "shelves", `{"compact":1}`, 400, `unknown field "compact"`)
	refused(t, base, deviceUser, "state", `{"target":"grand"}`, 400, `unknown field "target"`)
	refused(t, base, deviceUser, "composers", `{"compact":"yes"}`, 400, "compact")
	refused(t, base, deviceUser, "composers", `not json`, 400, "not the JSON expected")
}

// pyLen is how long Python's json.dumps makes this: what pianod writes down the line to the panel.
func pyLen(t *testing.T, v any) int {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return pythonLength(raw)
}

func TestPythonLengthIsWhatPythonWrites(t *testing.T) {
	for _, c := range []struct {
		doc  string
		want int
	}{
		{`{"a":1,"b":[1,2]}`, len(`{"a": 1, "b": [1, 2]}`)},
		// ó goes as a backslash, u and four digits; punctuation inside a string is as it is
		{`["Aragón, Op. 1:2"]`, len(`["Arag`) + 6 + len(`n, Op. 1:2"]`)},
		{`["𝄞"]`, 2 + 12 + 2}, // above U+FFFF: two such escapes
		{`["say \"a, b\""]`, len(`["say \"a, b\""]`)},
		{`[]`, 2},
	} {
		if got := pythonLength([]byte(c.doc)); got != c.want {
			t.Errorf("%s: %d, want %d", c.doc, got, c.want)
		}
	}
}

func TestLongListsComeInPagesTheBadgeCanRead(t *testing.T) { // pianod: test_long_lists_come_in_pages_the_badge_can_read
	items := make([]any, 300)
	for i := range items {
		items[i] = map[string]any{"id": fmt.Sprintf("file-id-%06d", i), "title": fmt.Sprintf("A rather long títle, Op. %d", i)}
	}
	var got []any
	pages := 0
	for offset := new(int); offset != nil; pages++ {
		r := paged(offset, "works", items)
		// the line pianod writes: the reply with "ok" and the panel's "rid" beside it
		line := map[string]any{"ok": true, "rid": 123456, "works": r["works"], "next": r["next"]}
		if n := pyLen(t, line); n >= 4096 || n > pageBytes+100 {
			t.Fatalf("a page of %d bytes", n)
		}
		got = append(got, r["works"].([]any)...)
		offset, _ = r["next"].(*int)
	}
	if !reflect.DeepEqual(got, items) || pages <= 5 {
		t.Fatalf("%d items in %d pages", len(got), pages)
	}
	if r := paged(nil, "works", items); len(r) != 1 || len(r["works"].([]any)) != 300 {
		t.Fatalf("asked for whole: %v", r) // the CLI: everything at once
	}
	if r := paged(new(int), "works", []any{}); len(r["works"].([]any)) != 0 || r["next"].(*int) != nil {
		t.Fatalf("%v", r)
	}
	huge := []any{strings.Repeat("x", 2*pageBytes), "y"}
	if r := paged(new(int), "works", huge); len(r["works"].([]any)) != 1 || *r["next"].(*int) != 1 {
		t.Fatalf("an item too long for a page must still go, alone: %v", r["next"])
	}
	past := 7
	if r := paged(&past, "works", huge); len(r["works"].([]any)) != 0 || r["next"].(*int) != nil {
		t.Fatalf("%v", r)
	}
}

func TestEveryListThePanelAsksForAsItAsks(t *testing.T) { // pianod: test_every_list_the_panel_asks_for_as_it_asks
	s, base, _ := panelSite(t)
	addScore(t, s, "Ständchen", "Franz Schubert")
	fetch := func(cmd, key, more string) []any {
		t.Helper()
		items, offset := []any{}, any(0.0)
		for rid := 1; offset != nil; rid++ {
			r := panel(t, base, cmd, fmt.Sprintf(`{"offset":%v,"compact":1,"rid":%d%s}`, offset, rid, more))
			if _, echoed := r["rid"]; echoed {
				t.Fatalf("%s: the reply carries rid, which is pianod's to put back", cmd)
			}
			if _, has := r["next"]; !has {
				t.Fatalf("%s: a page with no next: %v", cmd, r)
			}
			items = append(items, r[key].([]any)...)
			offset = r["next"]
		}
		return items
	}
	composers := fetch("composers", "composers", "")
	// layout.C_*: slug, short, first, born, died, era, works
	if !reflect.DeepEqual(composers[0], []any{"bach-js", "Bach", "Johann Sebastian", 1685.0, 1750.0, "baroque", 2.0}) {
		t.Fatalf("%v", composers[0])
	}
	for _, c := range composers {
		works := fetch("works", "works", fmt.Sprintf(`,"slug":%q`, c.([]any)[0]))
		if len(works) != int(c.([]any)[6].(float64)) {
			t.Fatalf("%v lists %d", c, len(works))
		}
	}
	// layout.W_*: id, title, movement, performer, duration, composer (none in a composer's own list)
	if w := fetch("works", "works", `,"slug":"bach-js"`)[0]; !reflect.DeepEqual(w, []any{"file-id-000001", "Prelude", "I. Allegro", nil, 61.5, nil}) {
		t.Fatalf("%v", w)
	}
	pianists := fetch("pianists", "pianists", "")
	// layout.P_*: slug, name, short, born, died, works
	if !reflect.DeepEqual(pianists, []any{[]any{"bauer", "Harold Bauer", "Bauer", 1873.0, 1951.0, 1.0}}) {
		t.Fatalf("%v", pianists)
	}
	if w := fetch("pianist_works", "works", `,"slug":"bauer"`); !reflect.DeepEqual(w, []any{[]any{"file-id-000003", "Sonata No. 2", nil, "Bauer", 700.0, "Chopin"}}) {
		t.Fatalf("%v", w)
	}
	cols := panel(t, base, "shelves", `{"rid":9}`)["collections"].([]any)
	if len(cols) == 0 {
		t.Fatal("no collections")
	}
	for _, c := range cols {
		if len(fetch("collection", "works", fmt.Sprintf(`,"slug":%q`, c.(map[string]any)["slug"]))) == 0 {
			t.Fatalf("%v is empty", c)
		}
	}
	panel(t, base, "fav", `{"id":"file-id-000002","rid":10}`)
	if f := fetch("favourites", "works", ""); !reflect.DeepEqual(f, []any{[]any{"file-id-000002", "Fugue", nil, nil, nil, "Bach"}}) {
		t.Fatalf("%v", f)
	}
	fetch("recordings", "works", "")
}

func TestPlayComposerQueuesTheirWorksInOrder(t *testing.T) { // pianod: test_play_composer_runs_the_queue_to_the_end
	_, base, cmds := panelSite(t)
	if r := panel(t, base, "play", `{"slug":"bach-js","shuffle":false}`); len(r) != 1 {
		t.Fatalf("play answers with ok alone: %v", r)
	}
	if c := cmds(); c["cmd"] != "load" || c["piece"] != "file-id-000001" || c["play"] != true {
		t.Fatalf("%v", c)
	}
	if q := panel(t, base, "queue", `{}`); !reflect.DeepEqual(q["queue"], []any{"Prelude", "Fugue"}) || q["index"] != 0.0 {
		t.Fatalf("%v", q)
	}
	panel(t, base, "next", `{}`)
	if c := cmds(); c["cmd"] != "load" || c["piece"] != "file-id-000002" {
		t.Fatalf("%v", c)
	}
	if st := panel(t, base, "state", `{}`)["state"].(map[string]any); st["title"] != "Fugue" || st["index"] != 1.0 || st["count"] != 2.0 {
		t.Fatalf("%v", st)
	}
}

func TestPlayIdsPianistAllAndShuffle(t *testing.T) { // pianod: test_play_ids_and_queue, and the forms of cmd == "play"
	s, base, cmds := panelSite(t)
	queue := func() []any { return panel(t, base, "queue", `{}`)["queue"].([]any) }
	panel(t, base, "play", `{"ids":["file-id-000002"]}`)
	if c := cmds(); c["piece"] != "file-id-000002" || !reflect.DeepEqual(queue(), []any{"Fugue"}) {
		t.Fatalf("%v %v", c, queue())
	}
	panel(t, base, "play", `{"pianist":"bauer","shuffle":true}`)
	if c := cmds(); c["piece"] != "file-id-000003" {
		t.Fatalf("%v", c)
	}
	score := addScore(t, s, "Air", "Bach, J.S.")
	panel(t, base, "play", `{"all":true}`) // by composer's full name, then title; the scores among them
	if q := queue(); !reflect.DeepEqual(q, []any{"Sonata No. 2", "Air", "Fugue", "Prelude"}) {
		t.Fatalf("%v", q)
	}
	if c := cmds(); c["piece"] != "file-id-000003" {
		t.Fatalf("%v", c)
	}
	panel(t, base, "play", `{"all":true,"shuffle":true,"rid":4}`) // "Surprise me", as the panel sends it
	q := queue()
	if c := cmds(); len(q) != 4 || c["title"] != q[0] {
		t.Fatalf("%v %v", q, c)
	}
	panel(t, base, "play", fmt.Sprintf(`{"ids":["file-id-000001",%q],"shuffle":false}`, score))
	if q := queue(); !reflect.DeepEqual(q, []any{"Prelude", "Air"}) {
		t.Fatalf("%v", q)
	}
	// ids win over slug, as they did (pianod looked for ids first)
	panel(t, base, "play", `{"ids":["file-id-000003"],"slug":"bach-js"}`)
	if q := queue(); !reflect.DeepEqual(q, []any{"Sonata No. 2"}) {
		t.Fatalf("%v", q)
	}
}

func TestPlayNeedsSomethingToPlay(t *testing.T) { // pianod: test_play_needs_a_target
	s, base, _ := panelSite(t)
	refused(t, base, deviceUser, "play", `{}`, 400, "play needs ids, slug, pianist or all")
	refused(t, base, deviceUser, "play", `{"shuffle":true}`, 400, "play needs ids, slug, pianist or all")
	refused(t, base, deviceUser, "play", `{"all":false}`, 400, "play needs ids, slug, pianist or all")
	refused(t, base, deviceUser, "play", `{"ids":[]}`, 400, "nothing to play there")
	refused(t, base, deviceUser, "play", `{"ids":["file-id-999999"]}`, 400, "no such work")
	refused(t, base, deviceUser, "play", `{"ids":["recording:take.mid"]}`, 400, "no such work")
	refused(t, base, deviceUser, "play", `{"slug":"nobody"}`, 400, `no such composer "nobody"`)
	refused(t, base, deviceUser, "play", `{"pianist":"nobody"}`, 400, `no such pianist "nobody"`)
	refused(t, base, deviceUser, "play", `{"favourites":true}`, 400, `unknown field "favourites"`)
	if q := panel(t, base, "queue", `{}`); len(q["queue"].([]any)) != 0 || q["index"] != -1.0 {
		t.Fatalf("a refused play queued something: %v", q)
	}
	// a shelf with a work whose file never arrived plays the rest of it; asked for by id, it is refused
	if err := os.Remove(filepath.Join(filepath.Dir(s.lib.JSONPath()), "midi-files", "file-id-000001.mid")); err != nil {
		t.Fatal(err)
	}
	panel(t, base, "play", `{"slug":"bach-js"}`)
	if q := panel(t, base, "queue", `{}`)["queue"]; !reflect.DeepEqual(q, []any{"Fugue"}) {
		t.Fatalf("%v", q)
	}
	refused(t, base, deviceUser, "play", `{"ids":["file-id-000002","file-id-000001"]}`, 400, "no such work")
	s.hub = hub.New(s.pieces.Piece, time.Now) // a piano that has not connected
	refused(t, base, deviceUser, "play", `{"all":true}`, 400, "is off")
}

func TestTheTransport(t *testing.T) { // pianod: test_toggle_with_nothing_queued, and toggle, pause, resume, seek, prev, stop
	_, base, cmds := panelSite(t)
	for _, cmd := range []string{"toggle", "pause", "resume", "next", "prev"} {
		refused(t, base, deviceUser, cmd, `{}`, 400, "nothing is playing")
	}
	refused(t, base, deviceUser, "seek", `{"t":3}`, 400, "nothing is playing")
	panel(t, base, "play", `{"slug":"bach-js"}`)
	cmds()
	for _, step := range []struct{ cmd, body, sent string }{
		{"toggle", `{"rid":1}`, "pause"}, {"toggle", `{}`, "play"}, {"pause", `{}`, "pause"}, {"resume", `{}`, "play"},
		{"seek", `{"t":12.5}`, "seek"}, {"next", `{}`, "load"}, {"prev", `{}`, "load"}, {"stop", `{}`, "stop"},
	} {
		if r := panel(t, base, step.cmd, step.body); len(r) != 1 {
			t.Fatalf("%s answers with ok alone: %v", step.cmd, r)
		}
		c := cmds()
		if c["cmd"] != step.sent || (step.cmd == "seek" && c["t"] != 12.5) || (step.cmd == "prev" && c["piece"] != "file-id-000001") {
			t.Fatalf("%s sent the piano %v", step.cmd, c)
		}
	}
	refused(t, base, deviceUser, "seek", `{}`, 400, "t is required")
	if st := panel(t, base, "state", `{}`)["state"].(map[string]any); st["title"] != nil || st["count"] != 0.0 {
		t.Fatalf("after stop: %v", st)
	}
}

func TestFavouritesStarAndUnstar(t *testing.T) { // pianod: test_favourites_star_and_unstar_and_play
	s, base, _ := panelSite(t)
	if r := panel(t, base, "fav", `{"id":"file-id-000003","rid":7}`); r["fav"] != true || len(r) != 2 {
		t.Fatalf("%v", r) // (and no "id" or "rid" in the reply: test_the_panel_numbers_requests_with_rid…)
	}
	want := []any{map[string]any{"id": "file-id-000003", "title": "Sonata No. 2", "movement": nil, "performer": "Bauer",
		"duration": 700.0, "composer": "Chopin"}}
	if r := panel(t, base, "favourites", `{}`); !reflect.DeepEqual(r["works"], want) {
		t.Fatalf("%v", r)
	}
	if n := panel(t, base, "shelves", `{}`)["favourites"]; n != 1.0 {
		t.Fatalf("%v", n)
	}
	// the piano's own stars: nobody's web favourites, and nobody's web favourites are the piano's
	if got := s.favs.list("grand"); !reflect.DeepEqual(got, []string{"file-id-000003"}) || len(s.favs.list("anna")) != 0 {
		t.Fatalf("%v", got)
	}
	if _, err := s.favs.toggle("anna", "file-id-000001"); err != nil {
		t.Fatal(err)
	}
	if r := panel(t, base, "favourites", `{}`); len(r["works"].([]any)) != 1 {
		t.Fatalf("%v", r)
	}
	panel(t, base, "play", `{"ids":["file-id-000003"]}`)
	if st := panel(t, base, "state", `{}`)["state"].(map[string]any); st["fav"] != true {
		t.Fatalf("%v", st)
	}
	if r := panel(t, base, "fav", `{"id":"file-id-000003"}`); r["fav"] != false {
		t.Fatalf("%v", r)
	}
	if st := panel(t, base, "state", `{}`)["state"].(map[string]any); st["fav"] != false {
		t.Fatalf("%v", st)
	}
	if r := panel(t, base, "favourites", `{}`); len(r["works"].([]any)) != 0 {
		t.Fatalf("%v", r)
	}
	refused(t, base, deviceUser, "fav", `{"id":"file-id-999999"}`, 400, "no such work")
	refused(t, base, deviceUser, "fav", `{}`, 400, "id is required")
	// a favourite whose work has since left the library is not listed, nor counted
	if _, err := s.favs.toggle("grand", "file-id-000777"); err != nil {
		t.Fatal(err)
	}
	if r := panel(t, base, "shelves", `{}`); r["favourites"] != 0.0 {
		t.Fatalf("%v", r)
	}
}

func TestTheStateThePanelShows(t *testing.T) { // pianod: test_status_shape, the queue's side of state()
	s, base, _ := panelSite(t)
	idle := panel(t, base, "state", `{"rid":1}`)["state"]
	if want := map[string]any{"id": nil, "title": nil, "movement": nil, "composer": nil, "performer": nil, "roll": nil,
		"fav": false, "index": -1.0, "count": 0.0, "next_title": nil, "works": 3.0, "playing": false, "pos": 0.0, "len": 0.0}; !reflect.DeepEqual(idle, want) {
		t.Fatalf("idle:\n got %v\nwant %v", idle, want)
	}
	addScore(t, s, "Air", "Bach, J.S.")
	panel(t, base, "play", `{"ids":["file-id-000003","file-id-000001"]}`)
	code, r := call(t, base, deviceUser, "POST", "/api/device/report",
		`{"device":"grand","seq":1,"state":{"piece":"file-id-000003","playing":false,"pos":4.5,"duration":698.2,"transpose":0,"speed":1,"hands":null,"volume":90,"ended":false,"error":null,"n":2}}`)
	if code != 200 {
		t.Fatalf("report: %v", r)
	}
	got := panel(t, base, "state", `{}`)["state"]
	if want := map[string]any{"id": "file-id-000003", "title": "Sonata No. 2", "movement": nil, "composer": "Chopin",
		"performer": "Harold Bauer", "roll": "Duo-Art", "fav": false, "index": 0.0, "count": 2.0, "next_title": "Prelude",
		"works": 4.0, "playing": false, "pos": 4.5, "len": 698.2}; !reflect.DeepEqual(got, want) {
		t.Fatalf("playing:\n got %v\nwant %v", got, want)
	}
	panel(t, base, "next", `{}`)
	if st := panel(t, base, "state", `{}`)["state"].(map[string]any); st["movement"] != "I. Allegro" || st["next_title"] != nil || st["playing"] != true {
		t.Fatalf("%v", st)
	}
}

func TestReadyScoresAreUnderTheirComposers(t *testing.T) { // pianod: test_a_score_handed_over_by_saxy_plays_and_shows_under_its_composer
	s, base, cmds := panelSite(t)
	air := addScore(t, s, "Air", "Bach, J.S.")             // a composer the library has: among his works
	song := addScore(t, s, "Ständchen", "F. Schubert")     // one the table knows and the library has not
	tune := addScore(t, s, "A Tune", "Zed Bartleby-Quist") // one nobody knows
	if _, err := s.scores.AddUpload("later.musicxml", []byte("<score-partwise/>"), scores.Item{Title: "Not yet", Composer: "Bach, J.S."}); err != nil {
		t.Fatal(err) // (queued, not ready: it is in no list)
	}
	cs := panel(t, base, "composers", `{"compact":1}`)["composers"].([]any)
	want := []any{
		[]any{"bach-js", "Bach", "Johann Sebastian", 1685.0, 1750.0, "baroque", 3.0},
		[]any{"bartleby-quist", "Bartleby-Quist", "Zed", nil, nil, nil, 1.0},
		[]any{"chopin", "Chopin", "Frédéric", 1810.0, 1849.0, "romantic", 1.0},
		[]any{"schubert", "Schubert", "Franz", 1797.0, 1828.0, "romantic", 1.0},
	}
	if !reflect.DeepEqual(cs, want) {
		t.Fatalf("got %v\nwant %v", cs, want)
	}
	if got := titles(panel(t, base, "works", `{"slug":"bach-js"}`)["works"]); !reflect.DeepEqual(got, []string{"Prelude", "Fugue", "Air"}) {
		t.Fatalf("%v", got)
	}
	w := panel(t, base, "works", `{"slug":"schubert","compact":true}`)["works"].([]any)
	if !reflect.DeepEqual(w, []any{[]any{song, "Ständchen", nil, nil, 42.0, nil}}) {
		t.Fatalf("%v", w)
	}
	if sh := panel(t, base, "shelves", `{}`); sh["composers"] != 4.0 {
		t.Fatalf("%v", sh)
	}
	panel(t, base, "play", `{"slug":"bartleby-quist"}`)
	if c := cmds(); c["piece"] != tune || c["composer"] != "Zed Bartleby-Quist" {
		t.Fatalf("%v", c)
	}
	panel(t, base, "play", `{"slug":"bach-js"}`)
	if q := panel(t, base, "queue", `{}`)["queue"]; !reflect.DeepEqual(q, []any{"Prelude", "Fugue", "Air"}) {
		t.Fatalf("%v", q)
	}
	if r := panel(t, base, "fav", fmt.Sprintf(`{"id":%q}`, air)); r["fav"] != true {
		t.Fatalf("%v", r)
	}
	if f := panel(t, base, "favourites", `{"compact":1}`)["works"]; !reflect.DeepEqual(f, []any{[]any{air, "Air", nil, nil, 42.0, "Bach"}}) {
		t.Fatalf("%v", f)
	}
	if err := s.scores.Remove(song); err != nil {
		t.Fatal(err)
	}
	refused(t, base, deviceUser, "works", `{"slug":"schubert"}`, 400, `no such composer "schubert"`)
}

func TestACompactRowIsAThirdTheSizeAndValidUTF8(t *testing.T) {
	_, base, _ := panelSite(t)
	whole, _ := json.Marshal(panel(t, base, "composers", `{}`)["composers"])
	rows, _ := json.Marshal(panel(t, base, "composers", `{"compact":1}`)["composers"])
	if len(rows)*2 > len(whole) || !utf8.Valid(rows) {
		t.Fatalf("%d bytes compact, %d whole", len(rows), len(whole))
	}
}
