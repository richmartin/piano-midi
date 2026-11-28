package bars

// The bar editor's side of the server. The grammar and the rewriting are Saxy's `barpencil` (one
// implementation, theirs); these pin the contract it is called by: first against a stand-in
// (barstest), then against the real program where it has been built.

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"piano/internal/bars/barstest"
)

var fake []string

func TestMain(m *testing.M) {
	fake = barstest.Fake()
	os.Exit(m.Run())
}

func use(t *testing.T, bin ...string) {
	t.Helper()
	old := Bin
	Bin = bin
	t.Cleanup(func() { Bin = old })
}

const tiny = `<score-partwise><part id="P1"><measure number="1">C4/w|C3/w</measure>` +
	`<measure number="2">E4/w voice2|C3/w</measure><measure number="3">triplet|r/w</measure></part></score-partwise>`

type F = map[string]any

func staves(v any) []string {
	var out []string
	list, _ := v.([]any)
	for _, s := range list {
		out = append(out, s.(string))
	}
	return out
}

func refusal(t *testing.T, err error, code, words string) {
	t.Helper()
	var no *Error
	if !errors.As(err, &no) || no.Code != code || !strings.Contains(no.Error(), words) || no.Message == "" {
		t.Fatalf("wanted a %s refusal saying %q, got %#v", code, words, err)
	}
}

func fault(t *testing.T, err error, words string) {
	t.Helper()
	var f *Fault
	if !errors.As(err, &f) || !strings.Contains(err.Error(), words) {
		t.Fatalf("wanted a fault saying %q, got %#v", words, err)
	}
}

func TestTheCLIIsAskedInJSONAndItsRefusalsKeepTheirCodeAndWords(t *testing.T) {
	use(t, fake...)
	if !Installed() {
		t.Fatal("the stand-in isn't found")
	}
	bar, err := Ask("measure", F{"musicxml": tiny, "part": "P1", "n": "1"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(staves(bar["staves"]), []string{"C4/w", "C3/w"}) || bar["meter"] != "4/4" ||
		!strings.Contains(bar["musicxml"].(string), "<one-bar>") {
		t.Fatalf("got %v", bar)
	}
	_, err = Ask("measure", F{"musicxml": tiny, "part": "P1", "n": "9"})
	refusal(t, err, "bad_ref", "no bar 9 in part P1")
	_, err = Ask("preview", F{"musicxml": tiny, "part": "P1", "n": "1", "staves": []string{"C4", "C3/w"}})
	refusal(t, err, "bad_bar", "staff 1 adds up to 2 beats of 4")
	_, err = Ask("erase", F{"musicxml": tiny}) // misuse is ours, not the person's typing
	fault(t, err, "the bar editor failed: barpencil: no such op")
}

func TestNoCLIHereIsSaidPlainly(t *testing.T) {
	use(t, "/nonexistent/barpencil")
	if Installed() {
		t.Fatal("a program that isn't there is installed")
	}
	_, err := Ask("measure", F{"musicxml": tiny, "part": "P1", "n": "1"})
	fault(t, err, "isn't installed")
}

func script(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "barpencil")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAProgramThatMisbehavesIsAFaultNotARefusal(t *testing.T) {
	for body, words := range map[string]string{
		`cat >/dev/null; echo '{"error":{"code":"bad_bar","message":"x"}}'; exit 3`: "the bar editor failed: exit 3",
		`cat >/dev/null; echo 'not json'; exit 1`:                                   "the bar editor failed: exit 1",
		`cat >/dev/null; echo '[1]'`:                                                "the bar editor failed: exit 0",
		`cat >/dev/null; echo 'boom' >&2; exit 2`:                                   "the bar editor failed: boom",
	} {
		use(t, script(t, body))
		_, err := Ask("measure", F{})
		fault(t, err, words)
	}
	use(t, script(t, `cat >/dev/null; echo '{"error":{}}'; exit 1`)) // a refusal with no words is still one
	_, err := Ask("measure", F{})
	refusal(t, err, "refused", "refused")

	old := Timeout
	Timeout = 200 * time.Millisecond
	defer func() { Timeout = old }()
	use(t, script(t, `exec sleep 5`))
	began := time.Now()
	_, err = Ask("measure", F{})
	fault(t, err, "took too long")
	if time.Since(began) > 3*time.Second {
		t.Fatal("the wait wasn't cut short")
	}
}

func TestTheProgramComesFromTheEnvironment(t *testing.T) {
	for set, want := range map[string][]string{"": {"barpencil"}, "/opt/x/barpencil": {"/opt/x/barpencil"},
		"python3 fake.py": {"python3", "fake.py"}} {
		if got := binFrom(set); !reflect.DeepEqual(got, want) {
			t.Errorf("BARPENCIL=%q -> %v, want %v", set, got, want)
		}
	}
}

// --- against Saxy's real barpencil (image/build-barpencil.sh builds it from the pinned saxy
// commit). The grammar is tested in Saxy; this holds the contract relied on here to the real
// program, so a change there is seen here. Skipped where the binary hasn't been built.

func real(t *testing.T) {
	t.Helper()
	path := os.Getenv("BARPENCIL_REAL")
	if path == "" {
		path, _ = filepath.Abs(filepath.Join("..", "..", "..", "image", "cache", "barpencil-native"))
	}
	if st, err := os.Stat(path); err != nil || st.IsDir() {
		t.Skip("barpencil not built (image/build-barpencil.sh)")
	}
	use(t, path)
}

func note(step string, octave, staff int) string {
	return "<note><pitch><step>" + step + "</step><octave>" + string(rune('0'+octave)) + "</octave></pitch><duration>4</duration>" +
		"<voice>" + string(rune('0'+staff)) + "</voice><type>whole</type><staff>" + string(rune('0'+staff)) + "</staff></note>"
}

const attrs = `<attributes><divisions>1</divisions><key><fifths>0</fifths></key><time><beats>4</beats><beat-type>4` +
	`</beat-type></time><staves>2</staves><clef number="1"><sign>G</sign><line>2</line></clef>` +
	`<clef number="2"><sign>F</sign><line>4</line></clef></attributes>`

func realScore() string {
	s := `<?xml version="1.0"?>` + "\n" + `<score-partwise version="4.0"><part-list><score-part id="P1"><part-name>Piano` +
		`</part-name></score-part></part-list><part id="P1">`
	for i, b := range [][2]string{{"0", "C"}, {"1", "D"}, {"X2", "E"}} {
		s += `<measure number="` + b[0] + `">`
		if i == 0 {
			s += attrs
		}
		s += note(b[1], 5, 1) + "<backup><duration>4</duration></backup>" + note(b[1], 3, 2) + "</measure>"
	}
	return s + "</part></score-partwise>"
}

func ask(t *testing.T, op string, fields F) map[string]any {
	t.Helper()
	out, err := Ask(op, fields)
	if err != nil {
		t.Fatalf("%s: %v", op, err)
	}
	return out
}

func TestRealABarIsReadByItsNumberAsTheScoreSpellsIt(t *testing.T) {
	real(t)
	score := realScore()
	bar := ask(t, "measure", F{"musicxml": score, "part": "P1", "n": "1"})
	if bar["part"] != "P1" || bar["number"] != "1" || bar["meter"] != "4/4" || !reflect.DeepEqual(staves(bar["staves"]), []string{"D5/w", "D3/w"}) {
		t.Fatalf("got %v", bar)
	}
	if x := bar["musicxml"].(string); !strings.Contains(x, "<score-partwise") || !strings.Contains(x, "<clef") { // a one-bar score, attributes carried in
		t.Fatalf("the one-bar score is %s", x)
	}
	if got := staves(ask(t, "measure", F{"musicxml": score, "part": "P1", "n": "X2"})["staves"]); !reflect.DeepEqual(got, []string{"E5/w", "E3/w"}) {
		t.Fatalf("bar X2: %v", got)
	}
	if ask(t, "measure", F{"musicxml": score, "part": "P1", "n": "0"})["number"] != "0" {
		t.Fatal("bar 0 isn't number 0")
	}
}

func cut(t *testing.T, xml, n string) string {
	t.Helper()
	_, after, ok := strings.Cut(xml, `<measure number="`+n+`">`)
	if !ok {
		t.Fatalf("no bar %s in the score", n)
	}
	bar, _, _ := strings.Cut(after, "</measure>")
	return bar
}

func TestRealAPreviewWritesNothingAndARewriteChangesOnlyThatBar(t *testing.T) {
	real(t)
	score := realScore()
	typed := []string{"E5/h G5/h", "[C3 G3]/w"}
	seen := ask(t, "preview", F{"musicxml": score, "part": "P1", "n": "1", "staves": typed})
	if !reflect.DeepEqual(staves(seen["staves"]), typed) || seen["number"] != "1" {
		t.Fatalf("preview: %v", seen)
	}
	made := ask(t, "rewrite", F{"musicxml": score, "part": "P1", "n": "1", "staves": typed})
	if !reflect.DeepEqual(staves(made["bar"].(map[string]any)["staves"]), typed) {
		t.Fatalf("rewrite: %v", made["bar"])
	}
	written := made["musicxml"].(string)
	if cut(t, written, "0") != cut(t, score, "0") || cut(t, written, "X2") != cut(t, score, "X2") || cut(t, written, "1") == cut(t, score, "1") {
		t.Fatal("the rewrite didn't change that bar alone")
	}
	if got := staves(ask(t, "measure", F{"musicxml": written, "part": "P1", "n": "1"})["staves"]); !reflect.DeepEqual(got, typed) { // and it reads back
		t.Fatalf("read back as %v", got)
	}
}

func TestRealRefusalsComeWithTheirCodeAndWords(t *testing.T) {
	real(t)
	score := realScore()
	for _, c := range []struct {
		code, op string
		fields   F
	}{
		{"bad_bar", "preview", F{"n": "1", "staves": []string{"E5/h", "D3/w"}}},
		{"bad_ref", "measure", F{"n": "9"}},
		{"bad_ref", "measure", F{"n": "1", "part": "P7"}},
		{"bad_score", "measure", F{"n": "1", "musicxml": "<x/>"}},
	} {
		req := F{"musicxml": score, "part": "P1"}
		for k, v := range c.fields {
			req[k] = v
		}
		_, err := Ask(c.op, req)
		refusal(t, err, c.code, "")
	}
	_, err := Ask("preview", F{"musicxml": score, "part": "P1", "n": "1", "staves": []string{"E5/h", "D3/w"}})
	refusal(t, err, "bad_bar", "2 beats") // the person's own mistake, in words
	_, err = Ask("measure", F{"musicxml": score, "part": "P1", "n": "1", "bar": "1"})
	fault(t, err, "bar editor failed") // a request it can't take is our fault
}

func TestRealASecondVoiceIsReadAndKept(t *testing.T) {
	// What opens piano music to the editor: a staff's voices are read side by side ("A | B") and a
	// rewrite keeps the ones typed, so nothing is lost and the store's gate on a lost voice stays shut
	// only for bars with more voices than the grammar holds.
	real(t)
	score := realScore()
	if loses, _ := ask(t, "measure", F{"musicxml": score, "part": "P1", "n": "1"})["loses"].([]any); len(loses) != 0 {
		t.Fatalf("a plain bar loses %v", loses)
	}
	second := "<backup><duration>4</duration></backup><note><pitch><step>A</step><octave>4</octave></pitch>" +
		"<duration>4</duration><voice>3</voice><type>whole</type><staff>1</staff></note>"
	two := strings.Replace(score, `<measure number="1">`+note("D", 5, 1), `<measure number="1">`+note("D", 5, 1)+second, 1)
	if two == score {
		t.Fatal("the second voice wasn't added")
	}
	bar := ask(t, "measure", F{"musicxml": two, "part": "P1", "n": "1"})
	if staves, _ := bar["staves"].([]any); len(staves) != 2 || staves[0] != "D5/w | A4/w" {
		t.Fatalf("the two voices as read: %v", bar["staves"])
	}
	for _, l := range asList(bar["loses"]) {
		if m, _ := l.(map[string]any); m["what"] == "voice" {
			t.Fatalf("two voices on a staff are kept, yet it says one is lost: %v", bar["loses"])
		}
	}
	made := ask(t, "rewrite", F{"musicxml": two, "part": "P1", "n": "1", "staves": []string{"E5/w | A4/h B4/h", "D3/w"}})
	again := ask(t, "measure", F{"musicxml": made["musicxml"], "part": "P1", "n": "1"})
	if staves, _ := again["staves"].([]any); len(staves) != 2 || staves[0] != "E5/w | A4/h B4/h" {
		t.Fatalf("both voices as rewritten: %v", again["staves"])
	}
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}
