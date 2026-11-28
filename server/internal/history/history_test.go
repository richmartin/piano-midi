package history

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }
func (c *clock) at(s float64) {
	c.t = time.Unix(1_000_000_000, 0).Add(time.Duration(s * float64(time.Second)))
}

func open(t *testing.T) (*History, *clock) {
	t.Helper()
	c := &clock{}
	c.at(0)
	return New(t.TempDir(), c.now), c
}

func st(id string, pos float64, playing bool) State {
	return State{ID: id, Title: "T " + id, Composer: "C", Playing: playing, Pos: pos, Len: 100, Speed: 1}
}

const one, two = "file-id-000001", "file-id-000002"

func TestAListenHeardToTheEndThenAnother(t *testing.T) {
	h, c := open(t)
	for s := 0.0; s < 100; s += 10 {
		c.at(s)
		h.Tick("", "grand", st(one, s, true))
	}
	c.at(98)
	h.Tick("", "grand", st(one, 98, true))
	h.Tick("", "grand", st(two, 1, true))
	rows := h.Read("", 200)
	if len(rows) != 2 {
		t.Fatalf("rows: %+v", rows)
	}
	cur, done := rows[0], rows[1]
	if cur.ID != two || !cur.Now || cur.Finished {
		t.Fatalf("the listen in hand: %+v", cur)
	}
	if done.ID != one || !done.Finished || done.Heard != 98 || done.Title != "T "+one || done.Composer != "C" || done.Len != 100 {
		t.Fatalf("the listen before it: %+v", done)
	}
	if done.T != 1_000_000_000 {
		t.Fatalf("it began at %v", done.T)
	}
}

func TestASkipARestartAndAStop(t *testing.T) {
	h, c := open(t)
	h.Tick("", "grand", st(one, 30, true))
	h.Tick("", "grand", st(one, 2, true)) // started again: a listen of its own
	h.Tick("", "grand", st(one, 12, true))
	h.Tick("", "grand", st(one, 12, false))
	c.at(1 + Idle.Seconds())
	h.Tick("", "grand", st(one, 12, false))
	rows := h.Read("", 200)
	if len(rows) != 2 || rows[0].Heard != 12 || rows[0].Finished || rows[0].Now || rows[1].Heard != 30 || rows[1].Finished {
		t.Fatalf("rows: %+v", rows)
	}
}

func TestAPauseShorterThanIdleIsTheSameListen(t *testing.T) {
	h, c := open(t)
	h.Tick("", "grand", st(one, 10, true))
	c.at(1)
	h.Tick("", "grand", st(one, 10, false))
	c.at(50)
	h.Tick("", "grand", st(one, 11, true))
	if rows := h.Read("", 200); len(rows) != 1 {
		t.Fatalf("rows: %+v", rows)
	}
}

// The server is told a state when it changes, not every second as pianod's history was: between
// two states a piece that is playing has gone on playing.
func TestTheTimeBetweenStatesCountsAsHeardWhilePlaying(t *testing.T) {
	h, c := open(t)
	h.Tick("", "grand", st(one, 0, true))
	c.at(97) // the device said it ended; the hub's next state is the next piece
	h.Tick("", "grand", st(two, 0, true))
	c.at(100)
	h.Tick("", "grand", st(two, 3, false)) // paused
	c.at(110)
	rows := h.Read("", 200)
	if len(rows) != 2 || rows[1].ID != one || rows[1].Heard != 97 || !rows[1].Finished {
		t.Fatalf("the first: %+v", rows)
	}
	if rows[0].Heard != 3 { // nothing is heard while paused
		t.Fatalf("the second: %+v", rows[0])
	}
	// half speed: half as much of the piece goes by; and never more than there is of it
	h.Tick("", "grand", State{ID: one, Playing: true, Pos: 0, Len: 100, Speed: 0.5})
	c.at(130)
	if rows := h.Read("", 1); rows[0].Heard != 10 {
		t.Fatalf("at half speed: %+v", rows[0])
	}
	c.at(1000)
	if rows := h.Read("", 1); rows[0].Heard != 100 {
		t.Fatalf("past the end: %+v", rows[0])
	}
}

// A listen is over, without another state from its device, once nothing has played for Idle (a
// browser tab that closed sends nothing more).
func TestAListenLeftIdleIsWrittenWhenAnythingElseHappens(t *testing.T) {
	h, c := open(t)
	h.Tick("anna", "tab-1", st(one, 20, true))
	h.Tick("anna", "tab-1", State{}) // the tab closed
	c.at(Idle.Seconds() + 1)
	h.Tick("", "grand", State{})
	raw, err := os.ReadFile(filepath.Join(h.dir, "user-anna.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// one row a listen, the fields and their order as pianod wrote them
	want := `{"t":999999980,"id":"file-id-000001","title":"T file-id-000001","composer":"C","len":100,"heard":20,"finished":false}` + "\n"
	if string(raw) != want {
		t.Fatalf("the file:\n%s\nwant:\n%s", raw, want)
	}
}

func TestEachPersonHearsTheGrandAndTheirOwnDevices(t *testing.T) {
	h, c := open(t)
	h.Tick("", "grand", st(one, 50, true))
	c.at(10)
	h.Tick("anna", "tab-1", st(two, 5, true))
	c.at(20)
	h.Tick("ben", "tab-2", st("file-id-000003", 5, true))
	c.at(30)
	h.Tick("anna", "tab-1", st("file-id-000004", 0, true))
	c.at(40)
	h.Flush()
	ids := func(rows []Listen) string {
		var out []string
		for _, r := range rows {
			out = append(out, strings.TrimPrefix(r.ID, "file-id-00000"))
		}
		return strings.Join(out, " ")
	}
	if got := ids(h.Heard("anna", 40)); got != "4 2 1" { // newest first; not ben's
		t.Fatalf("anna heard %q", got)
	}
	if got := ids(h.Heard("ben", 40)); got != "3 1" {
		t.Fatalf("ben heard %q", got)
	}
	if got := ids(h.Heard("anna", 2)); got != "4 2" {
		t.Fatalf("the latest two: %q", got)
	}
	// it is all on disk: another History over the same directory reads the same
	again := New(h.dir, c.now)
	if got := ids(again.Heard("anna", 40)); got != "4 2 1" {
		t.Fatalf("read again: %q", got)
	}
}

func TestBarelyStartedListensAndOddOwnersAreNotKept(t *testing.T) {
	h, _ := open(t)
	h.Tick("", "grand", st(one, 0.5, true)) // under a second heard: not a listen
	h.Tick("../etc", "tab-9", st(two, 30, true))
	h.Flush()
	if rows := h.Read("", 10); len(rows) != 0 {
		t.Fatalf("rows: %+v", rows)
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(h.dir), "*"))
	if len(left) > 1 {
		t.Fatalf("written outside the history: %v", left)
	}
	if rows := h.Read("../etc", 10); len(rows) != 0 {
		t.Fatalf("rows: %+v", rows)
	}
}

func TestALineThatIsNotARowIsSkipped(t *testing.T) {
	h, _ := open(t)
	if err := os.MkdirAll(h.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"t":1,"id":"a","title":"A","composer":"C","len":10,"heard":10,"finished":true}` + "\nnot json\n" +
		`{"t":2,"id":"b","title":"B","composer":"C","len":10,"heard":3,"finished":false}` + "\n"
	if err := os.WriteFile(filepath.Join(h.dir, "grand.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	rows := h.Read("", 10)
	if len(rows) != 2 || rows[0].ID != "b" || rows[1].ID != "a" || !rows[1].Finished {
		t.Fatalf("rows: %+v", rows)
	}
}
