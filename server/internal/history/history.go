// Package history is what was played, and how much of it: for the companion ("you liked X last
// week"). It is told each state of each target as the play hub tells the pages; there are no hooks
// into the many ways a piece starts or stops. A listen begins when something plays that isn't the
// listen in hand on that target (another work, or the same one started again), and is written when
// it ends: another listen begins there, or nothing has played there for Idle.
//
// One JSON row a listen, appended to a file under the directory: grand.jsonl for the family's
// piano, user-<id>.jsonl for what a person played on their own devices. The rows are as pianod
// wrote them in its history.jsonl, so the piano's old file can be put here as grand.jsonl:
//
//	{"t": wall time it began, "id": work, "title", "composer", "len": seconds,
//	 "heard": the furthest point reached, seconds, "finished": heard to (near) the end}
package history

import (
	"bufio"
	"encoding/json"
	"log"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"sync"
	"time"
)

const (
	Idle     = 120 * time.Second // stopped or paused this long: the listen is over
	EndSlack = 5.0               // within this of the end counts as finished
	Restart  = 5.0               // the position going back further than this is a fresh listen
)

// Listen is one row: a work that was played, and how far.
type Listen struct {
	T        float64 `json:"t"`
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	Composer string  `json:"composer"`
	Len      float64 `json:"len"`
	Heard    float64 `json:"heard"`
	Finished bool    `json:"finished"`
	Now      bool    `json:"now,omitempty"` // still in hand (never written)
}

// State is as much of a target's state as a listen is made from.
type State struct {
	ID, Title, Composer string
	Playing             bool
	Pos, Len            float64 // seconds, in the piece's own time
	Speed               float64 // 1 as written (0 is taken as 1)
}

// inHand is the listen going on at one target.
type inHand struct {
	owner string
	Listen
	// where the piece was and when, to carry it forward: states come when something changes, not
	// every second, and a piece that is playing goes on playing in between
	pos     float64
	at      time.Time
	speed   float64
	playing bool
	idle    time.Time // since when nothing has played; zero while playing
}

// History keeps the listens of every target.
type History struct {
	dir string
	now func() time.Time

	mu  sync.Mutex
	cur map[string]*inHand // by target
}

// New is the history kept in dir (made when there is first something to write).
func New(dir string, now func() time.Time) *History {
	return &History{dir: dir, now: now, cur: map[string]*inHand{}}
}

// Only such an owner gets a file: the name is built from it.
var plain = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,80}$`)

// path is the owner's file ("" is the grand's); none for an owner a file can't safely be named for.
func (h *History) path(owner string) (string, bool) {
	if owner == "" {
		return filepath.Join(h.dir, "grand.jsonl"), true
	}
	if !plain.MatchString(owner) {
		return "", false
	}
	return filepath.Join(h.dir, "user-"+owner+".jsonl"), true
}

// reached is how far the listen has been heard by now.
func (l *inHand) reached(now time.Time) float64 {
	heard := l.Heard
	if l.playing {
		heard = math.Max(heard, l.pos+now.Sub(l.at).Seconds()*l.speed)
	}
	if l.Len > 0 {
		heard = math.Min(heard, l.Len)
	}
	return heard
}

// Tick takes the state of a target now. owner is whose device it is: "" for the grand.
func (h *History) Tick(owner, target string, st State) {
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	l := h.cur[target]
	if l != nil {
		l.Heard, l.pos, l.at = l.reached(now), l.reached(now), now
	}
	if st.Playing && st.ID != "" {
		if l == nil || l.ID != st.ID || st.Pos+Restart < l.Heard {
			h.close(target)
			wall := float64(now.UnixMilli()) / 1000
			l = &inHand{owner: owner, Listen: Listen{T: round1(wall - st.Pos), ID: st.ID, Title: st.Title,
				Composer: st.Composer, Len: st.Len}}
			h.cur[target] = l
		}
		l.Heard = math.Max(l.Heard, st.Pos)
		l.pos, l.at, l.speed, l.playing, l.idle = st.Pos, now, st.Speed, true, time.Time{}
		if l.speed <= 0 {
			l.speed = 1
		}
	} else if l != nil {
		l.playing = false
		if l.idle.IsZero() {
			l.idle = now
		}
	}
	h.sweep(now)
}

// sweep writes the listens that have been idle long enough, whichever target they were on: a
// device that has gone sends no more states of its own.
func (h *History) sweep(now time.Time) {
	for target, l := range h.cur {
		if !l.idle.IsZero() && now.Sub(l.idle) >= Idle {
			h.close(target)
		}
	}
}

// close writes the listen in hand at a target, if there is one worth keeping.
func (h *History) close(target string) {
	l := h.cur[target]
	delete(h.cur, target)
	if l == nil || l.Heard < 1 {
		return
	}
	path, ok := h.path(l.owner)
	if !ok {
		return
	}
	row := l.Listen
	row.Heard = round1(row.Heard)
	row.Finished = row.Len > 0 && row.Heard >= row.Len-EndSlack
	line, _ := json.Marshal(row)
	if err := os.MkdirAll(h.dir, 0o755); err != nil {
		log.Printf("history: can't write (%v)", err)
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		log.Printf("history: can't write (%v)", err)
		return
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		log.Printf("history: can't write (%v)", err)
	}
}

// Flush writes every listen in hand (the server is stopping).
func (h *History) Flush() {
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	for target, l := range h.cur {
		l.Heard = l.reached(now)
		h.close(target)
	}
}

// Read is an owner's latest listens ("" is the grand's), newest first, with those in hand on top.
func (h *History) Read(owner string, limit int) []Listen {
	now := h.now()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sweep(now)
	rows := []Listen{}
	if path, ok := h.path(owner); ok {
		if f, err := os.Open(path); err == nil {
			sc := bufio.NewScanner(f)
			sc.Buffer(make([]byte, 64<<10), 1<<20)
			for sc.Scan() {
				var row Listen
				if json.Unmarshal(sc.Bytes(), &row) == nil && row.ID != "" {
					row.Now = false
					rows = append(rows, row)
				}
			}
			f.Close()
		}
	}
	if len(rows) > limit {
		rows = rows[len(rows)-limit:]
	}
	slices.Reverse(rows) // the file is oldest first
	for _, l := range h.cur {
		if l.owner == owner {
			row := l.Listen
			row.Heard, row.Finished, row.Now = round1(l.reached(now)), false, true
			rows = append(rows, row)
		}
	}
	newestFirst(rows)
	return rows[:min(limit, len(rows))]
}

// Heard is what a person heard lately, newest first: what the grand played (the family's piano is
// heard by the house) and what they played on their own devices.
func (h *History) Heard(user string, limit int) []Listen {
	rows := h.Read("", limit)
	if user != "" {
		rows = append(rows, h.Read(user, limit)...)
	}
	newestFirst(rows)
	return rows[:min(limit, len(rows))]
}

// newestFirst puts the listens in hand on top, then the rest by when they began. Rows that began
// together stay as they were.
func newestFirst(rows []Listen) {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Now != rows[j].Now {
			return rows[i].Now
		}
		return rows[i].T > rows[j].T
	})
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
