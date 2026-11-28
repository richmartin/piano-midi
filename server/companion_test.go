package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"piano/internal/hub"
	"piano/internal/library"
	"piano/internal/scores"
	"piano/internal/zeus"
)

// modelFake stands in for Zeus's chat: it answers the plan call with plan, and the reply call by
// choosing the first work it was shown that is in choose (as a model would, by id). It keeps what
// it was asked.
type modelFake struct {
	mu         sync.Mutex
	plan       string
	action     string
	choose     []string
	status     int // when set, every call fails with it
	prompts    []string
	priorities []string
}

func (m *modelFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var req struct {
		Prompt, System string
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	m.prompts, m.priorities = append(m.prompts, req.Prompt), append(m.priorities, r.Header.Get("X-Zeus-Priority"))
	if r.URL.Path != "/ai/v1/chat" || r.Header.Get("Authorization") != "Bearer t0ken" {
		http.Error(w, `{"error":"not for me"}`, http.StatusNotFound)
		return
	}
	if m.status != 0 {
		http.Error(w, `{"error":"no backend"}`, m.status)
		return
	}
	text := m.plan
	if strings.HasPrefix(req.System, "You are the companion") {
		ids := []string{}
		for _, id := range m.choose {
			if strings.Contains(req.Prompt, "\n"+id+" | ") {
				ids = append(ids, id)
				break
			}
		}
		b, _ := json.Marshal(map[string]any{"reply": "Here's some Bach.", "action": m.action, "ids": ids, "years": []any{}})
		text = string(b)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"text": text, "model": "stand-in"})
}

func (m *modelFake) asked() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.prompts...)
}

const askLibrary = `{"version": 2, "pianists": [], "composers": [
 {"name": "Johann Sebastian Bach", "slug": "bach-js", "short": "Bach", "born": 1685, "died": 1750, "era": "baroque", "works": [
  {"id": "file-id-000001", "title": "Prelude", "duration": 60,
   "stats": {"npm": 400, "notes": 400, "vel": 60, "pitch": 60, "low": 36, "high": 84, "pedal": 0, "poly": 1, "key": "C major", "keyfit": 0.9}},
  {"id": "file-id-000002", "title": "Invention No. 1", "duration": 80}]}]}`

// askSite is the test site with a library, favourites, the history fed from the hub, and the
// companion asking model (nil: Zeus is not set up).
func askSite(t *testing.T, model *modelFake) (*Server, string) {
	t.Helper()
	s, base := site(t)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "library", "midi-files"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"file-id-000001", "file-id-000002"} {
		_ = os.WriteFile(filepath.Join(dir, "library", "midi-files", id+".mid"), []byte("MThd"), 0o644)
	}
	if err := os.WriteFile(filepath.Join(dir, "library", "library.json"), []byte(askLibrary), 0o644); err != nil {
		t.Fatal(err)
	}
	s.lib = library.Open(filepath.Join(dir, "library"))
	s.favs = &favourites{dir: filepath.Join(dir, "favourites")}
	z := &zeus.Client{}
	if model != nil {
		srv := httptest.NewServer(model)
		t.Cleanup(srv.Close)
		z = &zeus.Client{URL: srv.URL, Token: "t0ken"}
	}
	s.ask = newAsking(dir, z, s.hub)
	for name, c := range s.companion() {
		s.commands[name] = c
	}
	return s, base
}

const hello = `{"messages":[{"role":"user","text":"play anything"}]}`

func playing() *modelFake {
	return &modelFake{plan: `{"search": true, "order": "fastest"}`, action: "play", choose: []string{"file-id-000001"}}
}

func TestTheCompanionSaysWhetherItIsSetUp(t *testing.T) {
	_, base := askSite(t, nil)
	if code, r := call(t, base, "anna", "POST", "/api/companion", `{"probe":true}`); code != 200 || r["ready"] != false {
		t.Fatalf("probe: %d %v", code, r)
	}
	code, r := call(t, base, "anna", "POST", "/api/companion", hello)
	if code != 503 || r["ok"] != false || !strings.Contains(r["error"].(string), "set up") {
		t.Fatalf("a turn with no Zeus: %d %v", code, r)
	}
	_, base = askSite(t, playing())
	if code, r := call(t, base, "anna", "POST", "/api/companion", `{"probe":true}`); code != 200 || r["ready"] != true {
		t.Fatalf("probe: %d %v", code, r)
	}
}

func TestATurnPlaysOnTheGrandAndWhenItIsOffSaysSo(t *testing.T) {
	model := playing()
	s, base := askSite(t, model)
	// the grand is off: the suggestion stands, with why it isn't playing
	code, r := call(t, base, "anna", "POST", "/api/companion", hello)
	if code != 200 || r["ok"] != true || r["action"] != "suggest" || r["error"] != "The grand piano is off" || r["reply"] != "Here's some Bach." {
		t.Fatalf("with the grand off: %d %v", code, r)
	}
	want := map[string]any{"id": "file-id-000001", "title": "Prelude", "movement": nil, "composer": "Bach", "duration": 60.0}
	if works := r["works"].([]any); len(works) != 1 || !sameMap(works[0].(map[string]any), want) {
		t.Fatalf("works: %v", r["works"])
	}
	for _, p := range model.priorities {
		if p != "interactive" {
			t.Fatalf("priorities: %v", model.priorities)
		}
	}
	if len(model.priorities) != 2 {
		t.Fatalf("a turn is two calls, not %d", len(model.priorities))
	}

	if _, _, err := s.hub.Connect(hub.Grand, "grand", "", ""); err != nil {
		t.Fatal(err)
	}
	code, r = call(t, base, "anna", "POST", "/api/companion", hello)
	if code != 200 || r["action"] != "play" || r["error"] != nil {
		t.Fatalf("with the grand on: %d %v", code, r)
	}
	if st, _ := s.hub.StateOf(hub.Grand, "anna"); st.ID != "file-id-000001" || !st.Playing {
		t.Fatalf("the grand: %+v", st)
	}
}

func sameMap(a, b map[string]any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func TestTheCompanionKnowsWhatIsPlayingTheFavouritesAndWhatWasHeard(t *testing.T) {
	model := playing()
	s, base := askSite(t, model)
	if _, _, err := s.hub.Connect("tab-1", "speakers", "This device", "anna"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.favs.toggle("anna", "file-id-000002"); err != nil {
		t.Fatal(err)
	}
	// on her own device, not the grand (which is off)
	turn := `{"target":"tab-1","messages":[{"role":"user","text":"play anything"}]}`
	if code, r := call(t, base, "anna", "POST", "/api/companion", turn); code != 200 || r["action"] != "play" {
		t.Fatalf("on her own device: %d %v", code, r)
	}
	if st, _ := s.hub.StateOf("tab-1", "anna"); st.ID != "file-id-000001" || !st.Playing {
		t.Fatalf("her device: %+v", st)
	}
	if code, r := call(t, base, "anna", "POST", "/api/companion", turn); code != 200 {
		t.Fatalf("again: %d %v", code, r)
	}
	last := model.asked()[3]
	for _, want := range []string{"The library has 2 works by 1 composers.", "\nPlaying now: Bach: Prelude.\n",
		"\nFavourites: Bach: Invention No. 1\n", "\nPlayed lately (newest first): Bach: Prelude (not finished)\n",
		// what she is hearing now is not offered again
		"matched 1 works; the ones to choose from:\nfile-id-000002 | Johann Sebastian Bach | Invention No. 1 | composer 1685-1750 | 1 min\n"} {
		if !strings.Contains(last, want) {
			t.Fatalf("%q is not in what the model was told:\n%s", want, last)
		}
	}
	// ben has his own favourites and has heard nothing of anna's device; and it is not his to play on
	if code, r := call(t, base, "ben", "POST", "/api/companion", hello); code != 200 || r["action"] != "suggest" {
		t.Fatalf("ben: %d %v", code, r)
	}
	if last = model.asked()[5]; !strings.Contains(last, "\nFavourites: none yet\nPlayed lately (newest first): nothing yet\n") {
		t.Fatalf("ben's:\n%s", last)
	}
	asked := len(model.asked())
	code, r := call(t, base, "ben", "POST", "/api/companion", turn)
	if code != 400 || !strings.Contains(r["error"].(string), `no such target "tab-1"`) || len(model.asked()) != asked {
		t.Fatalf("ben on anna's device: %d %v", code, r)
	}
}

func TestTheScoresAreWorksTheCompanionCanChoose(t *testing.T) {
	model := &modelFake{plan: `{"search": true, "order": "relevance", "composers": ["Beethoven"]}`, action: "suggest"}
	s, base := askSite(t, model)
	s.scores = scores.New(t.TempDir(), nil)
	rec, err := s.scores.AddReady(scores.Handoff{Title: "Für Elise", Composer: "Ludwig van Beethoven"}, []byte("MThd"), nil)
	if err != nil {
		t.Fatal(err)
	}
	model.choose = []string{rec.ID}
	code, r := call(t, base, "anna", "POST", "/api/companion", `{"messages":[{"role":"user","text":"some Beethoven?"}]}`)
	if code != 200 || r["action"] != "suggest" || r["works"].([]any)[0].(map[string]any)["id"] != rec.ID {
		t.Fatalf("%d %v\n%s", code, r, model.asked()[1])
	}
}

func TestTheCompanionRefusesWhatItCannotAnswer(t *testing.T) {
	model := playing()
	_, base := askSite(t, model)
	for _, c := range []struct {
		body, want string
	}{
		{`{"mesages":[]}`, `unknown field "mesages" (this takes messages, probe, target)`},
		{`{"messages":[{"role":"user","text":"hi","id":["x"]}]}`, `unknown field "id"`},
		{`{}`, "messages is required"},
		{`{"messages":[]}`, "messages is required"},
		{`{"messages":[{"role":"bot","text":"hi"},{"role":"user","text":"hi"}]}`, `messages[0].role is "bot"`},
		{`{"messages":[{"role":"user","text":"hi"},{"role":"assistant","text":"hello"}]}`, "say something"},
		{`{"messages":[{"role":"user","text":"  "}]}`, "say something"},
		{`{"probe":1}`, "not the JSON expected"},
		{`{"target":"nowhere","messages":[{"role":"user","text":"hi"}]}`, `no such target "nowhere"`},
	} {
		code, r := call(t, base, "anna", "POST", "/api/companion", c.body)
		if code != 400 || r["ok"] != false || !strings.Contains(r["error"].(string), c.want) {
			t.Errorf("%s: %d %v, want a 400 saying %q", c.body, code, r, c.want)
		}
	}
	if n := len(model.asked()); n != 0 {
		t.Fatalf("Zeus was asked %d times for requests that were refused", n)
	}
	res, err := http.Post(base+"/api/companion", "application/json", strings.NewReader(hello))
	if err != nil || res.StatusCode != 401 {
		t.Fatalf("nobody signed in: %v %v", res.StatusCode, err)
	}
	for _, token := range []string{deviceUser, appUser} { // the tokens that are not people
		if code, _ := call(t, base, token, "POST", "/api/companion", hello); code != 403 {
			t.Fatalf("%s: %d", token, code)
		}
	}
}

func TestZeusFailingIsNotTheCallersMistake(t *testing.T) {
	model := playing()
	model.status = 503
	_, base := askSite(t, model)
	code, r := call(t, base, "anna", "POST", "/api/companion", hello)
	if code != 502 || r["ok"] != false || r["error"] != "the companion is unavailable: the AI service said 503" {
		t.Fatalf("%d %v", code, r)
	}
}
