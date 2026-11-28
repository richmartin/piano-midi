package companion

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"piano/internal/history"
	"piano/internal/library"
	"piano/internal/zeus"
)

func f(v float64) *float64 { return &v }
func n(v int) *int         { return &v }

func stats(npm float64, key string, pitch, vel float64) *library.Stats {
	return &library.Stats{NPM: f(npm), Vel: f(vel), Pitch: f(pitch), Low: f(pitch - 20), High: f(pitch + 20),
		Pedal: f(0.5), Poly: f(1.5), Key: key, Keyfit: f(0.9), Notes: f(100)}
}

func work(id, title, composer, short, slug string, duration float64, s *library.Stats) library.Work {
	return library.Work{ID: id, Title: title, Composer: composer, ComposerShort: short, ComposerSlug: slug,
		Duration: duration, Stats: s}
}

func era(s string) *string { return &s }

var lib = Library{
	Works: []library.Work{
		work("w1", "Prelude, Op. 28 No. 4", "Frédéric Chopin", "Chopin", "chopin", 130, stats(80, "E minor", 52, 40)),
		work("w2", "Etude, Op. 10 No. 4", "Frédéric Chopin", "Chopin", "chopin", 120, stats(1400, "C# minor", 60, 80)),
		work("w3", "Rhapsody in Blue", "George Gershwin", "Gershwin", "gershwin", 750, stats(871, "G major", 67, 67)),
		work("w4", "Clair de Lune", "Claude Debussy", "Debussy", "debussy", 300, stats(200, "Db major", 70, 45)),
	},
	Composers: []library.Composer{
		{Name: "Frédéric Chopin", Slug: "chopin", Born: n(1810), Died: n(1849), Era: era("romantic")},
		{Name: "George Gershwin", Slug: "gershwin", Born: n(1898), Died: n(1937), Era: era("modern")},
		{Name: "Claude Debussy", Slug: "debussy", Born: n(1862), Died: n(1918), Era: era("modern")},
	},
}

// fake answers the plan call, then the reply call; it records the prompts.
type fake struct {
	answers []map[string]any
	prompts []string
	systems []string
	schemas []map[string]any
}

func zeusSays(plan, reply map[string]any) *fake { return &fake{answers: []map[string]any{plan, reply}} }

func (z *fake) ask(prompt, system string, schema map[string]any) (map[string]any, error) {
	z.prompts, z.systems, z.schemas = append(z.prompts, prompt), append(z.systems, system), append(z.schemas, schema)
	a := z.answers[0]
	z.answers = z.answers[1:]
	return a, nil
}

type obj = map[string]any

func say(text string, before ...Message) []Message {
	return append(before, Message{Role: "user", Text: text})
}

func ids(r Reply) string {
	var out []string
	for _, w := range r.Works {
		out = append(out, w.ID)
	}
	return strings.Join(out, " ")
}

func turn(t *testing.T, z *fake, messages []Message, favourites []string, heard []history.Listen) Reply {
	t.Helper()
	r, err := Turn(lib, messages, favourites, heard, Now{}, z.ask)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func shortlist(t *testing.T, z *fake) []string {
	t.Helper()
	_, after, found := strings.Cut(z.prompts[1], "the ones to choose from:\n")
	if !found {
		t.Fatalf("no shortlist in:\n%s", z.prompts[1])
	}
	list, _, _ := strings.Cut(after, "\n\nConversation:")
	return strings.Split(list, "\n")
}

func TestTheFastestIsFoundByCodeAndQuoted(t *testing.T) {
	z := zeusSays(obj{"search": true, "order": "fastest"},
		obj{"reply": "Chopin's Op. 10 No. 4, 1400 notes a minute!", "action": "suggest", "ids": []any{"w2"}})
	r := turn(t, z, say("What's the fastest piece?"), nil, nil)
	if r.Action != "suggest" || ids(r) != "w2" || r.Reply != "Chopin's Op. 10 No. 4, 1400 notes a minute!" {
		t.Fatalf("reply: %+v", r)
	}
	list := shortlist(t, z)
	if !strings.HasPrefix(list[0], "w2 |") || !strings.HasPrefix(list[1], "w3 |") { // fastest first
		t.Fatalf("shortlist: %q", list)
	}
	want := "w2 | Frédéric Chopin | Etude, Op. 10 No. 4 | composer 1810-1849 | 2 min | C# minor, 1400 npm, velocity 80, pitch 40-80 (median 60)"
	if list[0] != want {
		t.Fatalf("a work is shown as\n%s\nwant\n%s", list[0], want)
	}
	if z.systems[0] != PlanSystem || z.systems[1] != ReplySystem || !reflect.DeepEqual(z.schemas[0], PlanSchema) ||
		!reflect.DeepEqual(z.schemas[1], ReplySchema) {
		t.Fatal("the plan call then the reply call, each with its own system prompt and schema")
	}
	if z.prompts[0] != "Conversation so far:\nListener: What's the fastest piece?\n\nThe search for the listener's last message:" {
		t.Fatalf("the plan prompt: %q", z.prompts[0])
	}
}

func TestDarkAndBroodyRanksTheMinorLowSlowPieceFirst(t *testing.T) {
	for range 20 { // the ranking has a little chance in it; never enough to change this
		z := zeusSays(obj{"search": true, "order": "relevance", "darkness": 0.8, "energy": -0.3},
			obj{"reply": "Playing the E minor prelude.", "action": "play", "ids": []any{"w1"}})
		r := turn(t, z, say("Play something dark and broody"), nil, nil)
		if list := shortlist(t, z); !strings.HasPrefix(list[0], "w1 |") {
			t.Fatalf("shortlist: %q", list)
		}
		if r.Action != "play" {
			t.Fatalf("reply: %+v", r)
		}
	}
}

func TestItCantChooseAWorkItWasntShown(t *testing.T) {
	z := zeusSays(obj{"search": true, "order": "relevance", "composers": []any{"Debussy"}},
		obj{"reply": "Try this!", "action": "play", "ids": []any{"w3", "made-up"}})
	r := turn(t, z, say("Something by Debussy"), nil, nil)
	if r.Action != "none" || len(r.Works) != 0 || r.Works == nil {
		t.Fatalf("reply: %+v", r)
	}
	if list := shortlist(t, z); len(list) != 1 || !strings.HasPrefix(list[0], "w4 |") {
		t.Fatalf("shortlist: %q", list)
	}
}

func TestYesPlaysWhatWasSuggestedAndFavouritesAreInThePrompt(t *testing.T) {
	z := zeusSays(obj{"search": false, "order": "relevance"},
		obj{"reply": "Great. Playing it now.", "action": "play", "ids": []any{"w4"}})
	convo := say("Sure, let's try that.",
		Message{Role: "user", Text: "I don't know what to listen to"},
		Message{Role: "assistant", Text: "How about Clair de Lune?", IDs: []string{"w4"}})
	heard := []history.Listen{{ID: "w1", Title: "Prelude", Composer: "Chopin", Finished: true},
		{ID: "w3", Title: "Rhapsody in Blue", Composer: "Gershwin"}, {ID: "gone", Title: "No longer here", Composer: "X"}}
	r := turn(t, z, convo, []string{"w3", "gone"}, heard)
	if r.Action != "play" || ids(r) != "w4" {
		t.Fatalf("reply: %+v", r)
	}
	for _, want := range []string{
		"The library has 4 works by 3 composers.\n",
		"\nFavourites: Gershwin: Rhapsody in Blue\n",
		"\nPlayed lately (newest first): Chopin: Prelude; Gershwin: Rhapsody in Blue (not finished)\n",
		"\nWorks to choose from:\nw4 | Claude Debussy | Clair de Lune |", // no search: only what was mentioned
		"\n\nConversation:\nListener: I don't know what to listen to\n" +
			"Companion: How about Clair de Lune?  [works mentioned: w4 Debussy: Clair de Lune]\n" +
			"Listener: Sure, let's try that.\n\nYour answer to the listener's last message:",
	} {
		if !strings.Contains(z.prompts[1], want) {
			t.Fatalf("%q is not in the reply prompt:\n%s", want, z.prompts[1])
		}
	}
}

func TestAListWithYears(t *testing.T) {
	z := zeusSays(obj{"search": true, "order": "relevance", "composed_after": 1920.0, "wants_list": true},
		obj{"reply": "Yes:", "action": "list", "ids": []any{"w3"}, "years": []any{1924.0}})
	r := turn(t, z, say("Anything composed after 1920?"), nil, nil)
	raw, _ := json.Marshal(r)
	want := `{"reply":"Yes:","action":"list","works":[{"id":"w3","title":"Rhapsody in Blue","movement":null,"composer":"Gershwin","duration":750,"year":1924}]}`
	if string(raw) != want {
		t.Fatalf("reply:\n%s\nwant:\n%s", raw, want)
	}
	if strings.Contains(z.prompts[1], "w1 |") { // Chopin died in 1849
		t.Fatalf("Chopin was offered:\n%s", z.prompts[1])
	}
	if !strings.Contains(z.prompts[1], "The search for this request matched 1 works; the ones to choose from:") {
		t.Fatalf("the reply prompt:\n%s", z.prompts[1])
	}
}

func TestYearsAreOnlyGivenWithAListAndOnlyWholeOnes(t *testing.T) {
	z := zeusSays(obj{"search": true, "order": "fastest"},
		obj{"reply": "These.", "action": "suggest", "ids": []any{"w2", "w3"}, "years": []any{1830.0, 1924.0}})
	if r := turn(t, z, say("Something quick"), nil, nil); r.Works[0].Year != nil || r.Works[1].Year != nil {
		t.Fatalf("years on a suggestion: %+v", r.Works)
	}
	z = zeusSays(obj{"search": true, "order": "fastest"},
		obj{"reply": "These.", "action": "list", "ids": []any{"w2", "w3", "w4"}, "years": []any{nil, "1924"}})
	if r := turn(t, z, say("List them"), nil, nil); ids(r) != "w2 w3 w4" || r.Works[0].Year != nil || r.Works[1].Year != nil || r.Works[2].Year != nil {
		t.Fatalf("years that are none: %+v", r.Works)
	}
}

func TestWhatWasHeardLatelyIsLeftOutUnlessAskedForOrNothingElseFits(t *testing.T) {
	heard := []history.Listen{{ID: "w2", Title: "Etude", Composer: "Chopin", Finished: true}}
	z := zeusSays(obj{"search": true, "order": "fastest"}, obj{"reply": "x", "action": "none", "ids": []any{}})
	turn(t, z, say("Something quick"), nil, heard)
	if list := shortlist(t, z); len(list) != 3 || !strings.HasPrefix(list[0], "w3 |") {
		t.Fatalf("shortlist: %q", list)
	}
	z = zeusSays(obj{"search": true, "order": "fastest", "include_recent": true}, obj{"reply": "x", "action": "none", "ids": []any{}})
	turn(t, z, say("That quick one again"), nil, heard)
	if list := shortlist(t, z); len(list) != 4 || !strings.HasPrefix(list[0], "w2 |") {
		t.Fatalf("shortlist: %q", list)
	}
	z = zeusSays(obj{"search": true, "order": "relevance", "title_words": []any{"etude"}}, obj{"reply": "x", "action": "none", "ids": []any{}})
	turn(t, z, say("An étude"), nil, heard)
	if list := shortlist(t, z); len(list) != 1 || !strings.HasPrefix(list[0], "w2 |") {
		t.Fatalf("shortlist: %q", list)
	}
}

func TestTheSearchFilters(t *testing.T) {
	cat := newCatalogue(lib)
	found := func(q obj, favourites ...string) string {
		ws, total := cat.search(readPlan(q), favourites, nil)
		if total != len(ws) {
			t.Fatalf("total %d of %d", total, len(ws))
		}
		var out []string
		for _, w := range ws {
			out = append(out, w.ID)
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		q    obj
		want string
	}{
		{obj{"order": "slowest"}, "w1 w4 w3 w2"},
		{obj{"order": "loudest"}, "w2 w3 w4 w1"},
		{obj{"order": "quietest"}, "w1 w4 w3 w2"},
		{obj{"order": "lowest"}, "w1 w2 w3 w4"},
		{obj{"order": "highest"}, "w4 w3 w2 w1"},
		{obj{"order": "longest"}, "w3 w4 w1 w2"},
		{obj{"order": "shortest"}, "w2 w1 w4 w3"},
		{obj{"order": "oldest"}, "w1 w2 w4 w3"},
		{obj{"order": "newest"}, "w3 w4 w1 w2"},
		{obj{"order": "fastest", "composers": []any{"chopin", ""}}, "w2 w1"},
		{obj{"order": "fastest", "composers": []any{"Frederic"}}, "w2 w1"}, // typed without the accent
		{obj{"order": "fastest", "eras": []any{"modern"}}, "w3 w4"},
		{obj{"order": "fastest", "title_words": []any{"op.", "PRELUDE"}}, "w1"},
		{obj{"order": "fastest", "mode": "minor"}, "w2 w1"},
		{obj{"order": "fastest", "mode": "major"}, "w3 w4"},
		{obj{"order": "fastest", "composed_before": 1850.0}, "w2 w1"},
		{obj{"order": "relevance", "composed_after": 1900.0}, "w3 w4"}, // and then the newest first
		{obj{"order": "fastest", "min_minutes": 5.0}, "w3 w4"},
		{obj{"order": "fastest", "max_minutes": 2.0}, "w2"},
		{obj{"order": "fastest", "favourites_only": true}, "w3"},
		{obj{"order": "fastest", "composers": "Chopin", "eras": 7, "energy": "high"}, "w2 w3 w4 w1"}, // nonsense is no filter
	} {
		if got := found(c.q, "w3"); got != c.want {
			t.Errorf("%v found %q, want %q", c.q, got, c.want)
		}
	}
	// with no order asked for and no mood, it is a shuffle of everything
	if got := strings.Fields(found(obj{"order": "relevance"})); len(got) != 4 {
		t.Fatalf("a shuffle: %v", got)
	}
}

func TestAShortlistIsTwelveAndAListThirty(t *testing.T) {
	big := Library{Composers: lib.Composers}
	for i := range 40 {
		big.Works = append(big.Works, work("w"+strings.Repeat("x", i), "Piece", "George Gershwin", "Gershwin", "gershwin", 60, nil))
	}
	count := func(plan obj) int {
		z := zeusSays(plan, obj{"reply": "x", "action": "none"})
		if _, err := Turn(big, say("anything"), nil, nil, Now{}, z.ask); err != nil {
			t.Fatal(err)
		}
		return len(shortlist(t, z))
	}
	if got := count(obj{"order": "relevance"}); got != Shortlist { // a plan that doesn't say searches
		t.Fatalf("a shortlist of %d", got)
	}
	if got := count(obj{"search": true, "order": "relevance", "wants_list": true}); got != ListMax {
		t.Fatalf("a list of %d", got)
	}
}

func TestWhatIsPlayingNowIsSaid(t *testing.T) {
	z := zeusSays(obj{"search": false}, obj{"reply": "", "action": "dance"})
	r, err := Turn(lib, say("what's this?"), nil, nil, Now{Playing: true, Title: "Clair de Lune", Composer: "Debussy"}, z.ask)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(z.prompts[1], "\nPlaying now: Debussy: Clair de Lune.\nFavourites: none yet\nPlayed lately (newest first): nothing yet\nWorks to choose from:\n(none)\n") {
		t.Fatalf("the reply prompt:\n%s", z.prompts[1])
	}
	// an answer with nothing in it is owned up to, and an action there isn't is none
	if r.Reply != "Sorry, I lost my thread there." || r.Action != "none" {
		t.Fatalf("reply: %+v", r)
	}
}

func TestOnlyTheLastTurnsAreSentAndLongOnesAreCut(t *testing.T) {
	var convo []Message
	for i := range 14 {
		convo = append(convo, Message{Role: []string{"user", "assistant"}[i%2], Text: strings.Repeat("é", 1500)})
	}
	z := zeusSays(obj{"search": false}, obj{"reply": "x", "action": "none"})
	turn(t, z, say("and now?", convo...), nil, nil)
	_, sent, _ := strings.Cut(z.prompts[0], "Conversation so far:\n")
	sent, _, _ = strings.Cut(sent, "\n\nThe search")
	lines := strings.Split(sent, "\n")
	if len(lines) != Turns || lines[0] != "Companion: "+strings.Repeat("é", 1000) || lines[9] != "Listener: and now?" {
		t.Fatalf("%d lines, the first %d long", len(lines), len(lines[0]))
	}
}

func TestSomethingMustBeSaid(t *testing.T) {
	z := zeusSays(nil, nil)
	for _, messages := range [][]Message{nil, say("   "), {{Role: "assistant", Text: "hello"}}} {
		if _, err := Turn(lib, messages, nil, nil, Now{}, z.ask); !errors.Is(err, ErrNothingSaid) {
			t.Fatalf("%v: %v", messages, err)
		}
	}
	if len(z.prompts) != 0 {
		t.Fatal("Zeus was asked all the same")
	}
}

// --- the door to Zeus ---------------------------------------------------------------------------

func zeusAt(t *testing.T, h http.HandlerFunc) Zeus {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return Asker(&zeus.Client{URL: srv.URL, Token: "t0ken"})
}

func TestAskingZeusIsInteractiveAndReadsTheJSONInItsText(t *testing.T) {
	var sent map[string]any
	var priority string
	text := `{"search": true, "order": "fastest"}`
	ask := zeusAt(t, func(w http.ResponseWriter, r *http.Request) {
		sent, priority = nil, r.Header.Get("X-Zeus-Priority")
		_ = json.NewDecoder(r.Body).Decode(&sent)
		_ = json.NewEncoder(w).Encode(map[string]any{"text": text, "model": "m"})
	})
	got, err := ask("the prompt", PlanSystem, PlanSchema)
	if err != nil || got["search"] != true || got["order"] != "fastest" {
		t.Fatalf("got %v %v", got, err)
	}
	if priority != "interactive" { // a person is watching the dots
		t.Fatalf("priority %q", priority)
	}
	if sent["prompt"] != "the prompt" || sent["system"] != PlanSystem || sent["json"] != true || sent["temperature"] != 0.4 ||
		len(sent) != 5 || sent["schema"].(map[string]any)["required"].([]any)[0] != "search" {
		t.Fatalf("sent %v", sent)
	}
	text = "Here you are:\n```json\n{\"reply\": \"Hello\",\n \"action\": \"none\"}\n```\nEnjoy!" // a model that wrapped its JSON in prose
	if got, err := ask("p", ReplySystem, ReplySchema); err != nil || got["reply"] != "Hello" {
		t.Fatalf("got %v %v", got, err)
	}
	for _, text = range []string{"I'd suggest some Chopin.", "", "[1, 2]", "{not json}"} {
		var ce *Error
		if _, err := ask("p", ReplySystem, ReplySchema); !errors.As(err, &ce) || err.Error() != "the AI's answer didn't make sense" {
			t.Fatalf("%q: %v", text, err)
		}
	}
}

func TestZeusFailingIsSaidInTheCompanionsWords(t *testing.T) {
	status := 503
	ask := zeusAt(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, `{"error":"no backend"}`)
	})
	var ce *Error
	if _, err := ask("p", "s", PlanSchema); !errors.As(err, &ce) || err.Error() != "the AI service said 503" {
		t.Fatalf("a 503: %v", err)
	}
	status = 401
	if _, err := ask("p", "s", PlanSchema); !errors.As(err, &ce) || err.Error() != "the AI service said 401" {
		t.Fatalf("a 401: %v", err)
	}
	status = 200 // and an answer that is not Zeus's
	if _, err := ask("p", "s", PlanSchema); !errors.As(err, &ce) || err.Error() != "the AI's answer didn't make sense" {
		t.Fatalf("no text: %v", err)
	}
	gone := Asker(&zeus.Client{URL: "http://127.0.0.1:1", Token: "t"})
	if _, err := gone("p", "s", PlanSchema); !errors.As(err, &ce) || err.Error() != "the AI service didn't answer" {
		t.Fatalf("nobody there: %v", err)
	}
}

func TestZeusFailingEndsTheTurn(t *testing.T) {
	boom := &Error{"the AI service said 503"}
	_, err := Turn(lib, say("hi"), nil, nil, Now{}, func(string, string, map[string]any) (map[string]any, error) { return nil, boom })
	if !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
}
