// Package hub is where playing happens: the devices that are connected (the grand through pianod,
// a browser's own sound, a MIDI instrument plugged into a phone), and for each of them one session:
// the queue of pieces, which one is on, and the key, speed and hands chosen for it.
//
// The hub decides what is played; a device only plays it (docs/server.md has the protocol). So the
// queue behaves the same whatever the music comes out of, and a device stays small.
package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"sync"
	"time"
)

// Grand is the id of the one device that is not somebody's browser: the family's piano.
const Grand = "grand"

// Piece is what the hub needs to know of something playable.
type Piece struct {
	ID        string
	Title     string
	Movement  string
	Composer  string
	Performer string
	Roll      string
	Duration  float64
	Hands     []int // the staves that can be played or left out; nil for a recording
	Sheet     bool  // there is a printed score to follow
	// Stamp changes when the piece's notes do (a score performed again, a bar corrected): a
	// device that has the piece loaded is then holding the old notes.
	Stamp string
}

// Resolver finds a piece by id (a recording in the library, or a score).
type Resolver func(id string) (Piece, error)

// State is a device's report of itself (docs/server.md, "Reports").
type State struct {
	Piece     *string         `json:"piece"`
	Playing   bool            `json:"playing"`
	Pos       float64         `json:"pos"`
	Duration  float64         `json:"duration"`
	Transpose int             `json:"transpose"`
	Speed     float64         `json:"speed"`
	Hands     []int           `json:"hands"`
	Volume    int             `json:"volume"`
	Ended     bool            `json:"ended"`
	Error     *string         `json:"error"`
	N         int             `json:"n"`
	Device    json.RawMessage `json:"device,omitempty"`
}

// Target is a device as the page offers it.
type Target struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Ready bool   `json:"ready"`
}

// PageState is what the page follows for one target: the fields it has always read, per target.
type PageState struct {
	Type         string          `json:"type"`
	Target       string          `json:"target"`
	Kind         string          `json:"kind"`
	Name         string          `json:"name"`
	Ready        bool            `json:"ready"`
	Playing      bool            `json:"playing"`
	ID           string          `json:"id"`
	Title        string          `json:"title"`
	Movement     string          `json:"movement"`
	Composer     string          `json:"composer"`
	Performer    string          `json:"performer"`
	Roll         string          `json:"roll"`
	Pos          float64         `json:"pos"`
	Len          float64         `json:"len"`
	Index        int             `json:"index"`
	Count        int             `json:"count"`
	NextTitle    string          `json:"next_title"`
	Volume       int             `json:"volume"`
	Transpose    int             `json:"transpose"`
	Speed        float64         `json:"speed"`
	Sheet        bool            `json:"sheet"`
	Hands        []int           `json:"hands"`
	PlayingHands []int           `json:"playing_hands"`
	Error        string          `json:"error,omitempty"`
	Device       json.RawMessage `json:"device,omitempty"`
}

// PlayOptions is how a queue starts.
type PlayOptions struct {
	Shuffle   bool
	Transpose *int
	Speed     *float64
	Hands     []int
}

type device struct {
	id, kind, name, owner string
	out                   chan []byte // commands to the device; nil while it is off
	n                     int         // the last command number sent
	state                 State
	seen                  time.Time // when state was reported
	// the session
	queue     []Piece
	index     int
	transpose int
	speed     float64
	hands     []int // nil: all of them
	volume    int
	subs      map[chan PageState]bool
}

// Hub holds the devices and their sessions.
type Hub struct {
	mu      sync.Mutex
	resolve Resolver
	now     func() time.Time
	devs    map[string]*device

	// OnState, when set (before anything connects), is told every state the pages are told: of every
	// target, with whose device it is ("" for the grand). The history of what was played is kept from
	// it. It is called with the hub locked, so it must be quick and must not call the hub.
	OnState func(owner string, s PageState)
}

// New makes a hub with the grand in it, off until pianod connects.
func New(resolve Resolver, now func() time.Time) *Hub {
	h := &Hub{resolve: resolve, now: now, devs: map[string]*device{}}
	h.devs[Grand] = &device{id: Grand, kind: "grand", name: "The grand piano", speed: 1, volume: 100, index: -1,
		subs: map[chan PageState]bool{}}
	return h
}

// --- devices ---------------------------------------------------------------------------------

// Connect brings a device up: the channel carries its commands (JSON, to be written to its event
// stream) starting with a hello, and done is called when its stream closes. owner is the signed-in
// user for a browser device; "" for the grand, which only pianod may be.
func (h *Hub) Connect(id, kind, name, owner string) (<-chan []byte, func(), error) {
	if id == "" || len(id) > 80 {
		return nil, nil, errors.New("device: an id of up to 80 characters is required")
	}
	if kind != "grand" && kind != "speakers" && kind != "midi" {
		return nil, nil, fmt.Errorf("kind %q is not grand, speakers or midi", kind)
	}
	if (id == Grand) != (owner == "") || (id == Grand) != (kind == "grand") {
		return nil, nil, errors.New("only the piano itself connects as the grand")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	d := h.devs[id]
	if d == nil {
		d = &device{id: id, speed: 1, volume: 100, index: -1, subs: map[chan PageState]bool{}}
		h.devs[id] = d
	} else if d.owner != owner {
		return nil, nil, errors.New("that device belongs to someone else")
	}
	if d.out != nil { // the same device again (a reload, a dropped connection): the old stream ends
		close(d.out)
	}
	out := make(chan []byte, 32)
	d.kind, d.owner, d.out, d.n = kind, owner, out, 0
	if id != Grand || name != "" {
		d.name = name
	}
	// A device that has just come up has nothing loaded: what the session had on it is over.
	d.queue, d.index, d.state, d.seen = nil, -1, State{Speed: 1, Volume: d.volume}, h.now()
	h.send(d, map[string]any{"cmd": "hello"})
	h.push(d)
	return out, func() { h.disconnect(id, out) }, nil
}

func (h *Hub) disconnect(id string, out chan []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	d := h.devs[id]
	if d == nil || d.out != out { // already replaced by a newer connection
		return
	}
	close(d.out)
	d.out, d.queue, d.index, d.state = nil, nil, -1, State{Speed: 1, Volume: d.volume}
	h.push(d)
	if id != Grand && len(d.subs) == 0 {
		delete(h.devs, id)
	}
}

// send queues a command for the device. A device that has stopped reading is treated as gone
// rather than allowed to hold everyone up.
func (h *Hub) send(d *device, cmd map[string]any) {
	d.n++
	cmd["n"] = d.n
	b, _ := json.Marshal(cmd)
	select {
	case d.out <- b:
	default:
		close(d.out)
		d.out = nil
	}
}

// Report takes a device's state. When it says the piece has ended, the queue moves on.
func (h *Hub) Report(id, owner string, st State) error {
	if st.Speed == 0 {
		st.Speed = 1
	}
	if st.Pos < 0 || st.Duration < 0 || st.Speed < 0.25 || st.Speed > 2 || st.Volume < 0 || st.Volume > 127 ||
		st.Transpose < -12 || st.Transpose > 12 {
		return errors.New("report: pos, duration, speed (0.25–2), volume (0–127) or transpose (−12–12) is out of range")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	d := h.devs[id]
	if d == nil || d.owner != owner || d.out == nil {
		return errors.New("no such device connected")
	}
	d.state, d.seen = st, h.now()
	d.volume = st.Volume
	cur := d.current()
	if st.Ended && cur != nil && st.Piece != nil && *st.Piece == cur.ID {
		h.step(d, +1, true)
	}
	h.push(d)
	return nil
}

// Targets is where this user can play: the grand first, then their own browser devices.
func (h *Hub) Targets(user string) []Target {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []Target{}
	for _, d := range h.devs {
		if d.id == Grand || (d.owner == user && d.out != nil) {
			out = append(out, Target{ID: d.id, Kind: d.kind, Name: d.name, Ready: d.out != nil})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].ID == Grand) != (out[j].ID == Grand) {
			return out[i].ID == Grand
		}
		return out[i].Name+out[i].ID < out[j].Name+out[j].ID
	})
	return out
}

// --- the session ------------------------------------------------------------------------------

func (d *device) current() *Piece {
	if d.index < 0 || d.index >= len(d.queue) {
		return nil
	}
	return &d.queue[d.index]
}

// find is the device a user may act on (must be called with the lock held).
func (h *Hub) find(target, user string) (*device, error) {
	d := h.devs[target]
	if d == nil || (d.id != Grand && d.owner != user) {
		return nil, fmt.Errorf("no such target %q", target)
	}
	return d, nil
}

func (h *Hub) ready(target, user string) (*device, error) {
	d, err := h.find(target, user)
	if err != nil {
		return nil, err
	}
	if d.out == nil {
		return nil, fmt.Errorf("%s is off", d.name)
	}
	return d, nil
}

// load sends the current piece to the device, as written unless the session says otherwise.
func (h *Hub) load(d *device, play bool) {
	p := d.current()
	var hands any
	if d.hands != nil {
		hands = d.hands
	}
	h.send(d, map[string]any{"cmd": "load", "piece": p.ID, "events": "/api/pieces/" + p.ID + "/events",
		"title": p.Title, "composer": p.Composer, "duration": p.Duration, "at": 0,
		"transpose": d.transpose, "speed": d.speed, "hands": hands, "play": play})
	// until the device says otherwise, this is what it is doing
	d.state = State{Piece: &p.ID, Playing: play, Duration: p.Duration, Transpose: d.transpose, Speed: d.speed,
		Hands: d.hands, Volume: d.volume}
	d.seen = h.now()
}

// step moves along the queue; a piece chosen afresh starts as written. Past the end, it stops.
func (h *Hub) step(d *device, by int, play bool) {
	d.index += by
	d.transpose, d.speed, d.hands = 0, 1, nil
	if d.index < 0 {
		d.index = 0
	}
	if d.index >= len(d.queue) {
		d.queue, d.index = nil, -1
		d.state = State{Speed: 1, Volume: d.volume}
		h.send(d, map[string]any{"cmd": "stop"})
		return
	}
	h.load(d, play)
}

// Refresh is called when pieces may have changed (a score was performed again, a bar corrected).
// A device holds the notes of the piece it has loaded, so one that has such a piece on is sent it
// again, where it was and playing or not as it was, in the key and at the speed chosen: otherwise
// "carry on" would go on playing what the score used to be.
func (h *Hub) Refresh() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, d := range h.devs {
		cur := d.current()
		if cur == nil || d.out == nil {
			continue
		}
		now, err := h.resolve(cur.ID)
		if err != nil || now.Stamp == cur.Stamp {
			continue
		}
		at, playing := d.pos(h.now()), d.state.Playing
		*cur = now
		var hands any
		if d.hands != nil {
			hands = d.hands
		}
		h.send(d, map[string]any{"cmd": "load", "piece": now.ID, "events": "/api/pieces/" + now.ID + "/events",
			"title": now.Title, "composer": now.Composer, "duration": now.Duration, "at": at,
			"transpose": d.transpose, "speed": d.speed, "hands": hands, "play": playing})
		d.state.Duration, d.seen = now.Duration, h.now()
		h.push(d)
	}
}

// Play starts a queue on a target.
func (h *Hub) Play(target, user string, ids []string, opt PlayOptions) error {
	if len(ids) == 0 {
		return errors.New("nothing to play")
	}
	queue := make([]Piece, 0, len(ids))
	for _, id := range ids {
		p, err := h.resolve(id)
		if err != nil {
			return err
		}
		queue = append(queue, p)
	}
	if opt.Shuffle {
		rand.Shuffle(len(queue), func(i, j int) { queue[i], queue[j] = queue[j], queue[i] })
	}
	if opt.Transpose != nil && (*opt.Transpose < -12 || *opt.Transpose > 12) {
		return errors.New("transpose is from −12 to 12 half steps")
	}
	if opt.Speed != nil && (*opt.Speed < 0.25 || *opt.Speed > 2) {
		return errors.New("speed is from 0.25 to 2")
	}
	if opt.Hands != nil {
		if err := handsOK(queue[0], opt.Hands); err != nil {
			return err
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	d, err := h.ready(target, user)
	if err != nil {
		return err
	}
	d.queue, d.index, d.transpose, d.speed, d.hands = queue, 0, 0, 1, nil
	if opt.Transpose != nil {
		d.transpose = *opt.Transpose
	}
	if opt.Speed != nil {
		d.speed = *opt.Speed
	}
	if opt.Hands != nil {
		d.hands = sorted(opt.Hands)
	}
	h.load(d, true)
	h.push(d)
	return nil
}

func sorted(v []int) []int {
	out := append([]int(nil), v...)
	sort.Ints(out)
	return out
}

func handsOK(p Piece, play []int) error {
	if len(p.Hands) == 0 {
		return errors.New("this piece has no hands to choose between (it isn't a score that was performed, " +
			"or its notes don't say which hand they are)")
	}
	has := map[int]bool{}
	for _, s := range p.Hands {
		has[s] = true
	}
	if len(play) == 0 {
		return fmt.Errorf("the hands to play must be some of %v, and at least one", p.Hands)
	}
	for _, s := range play {
		if !has[s] {
			return fmt.Errorf("the hands to play must be some of %v, and at least one", p.Hands)
		}
	}
	return nil
}

// with runs fn on a ready target that has a piece on, then tells the subscribers.
func (h *Hub) with(target, user string, fn func(d *device, p *Piece) error) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	d, err := h.ready(target, user)
	if err != nil {
		return err
	}
	p := d.current()
	if p == nil {
		return errors.New("nothing is playing there")
	}
	if err := fn(d, p); err != nil {
		return err
	}
	h.push(d)
	return nil
}

// Toggle pauses what is playing, or carries on.
func (h *Hub) Toggle(target, user string) error {
	return h.with(target, user, func(d *device, _ *Piece) error {
		if d.state.Playing {
			d.freeze(h.now())
			h.send(d, map[string]any{"cmd": "pause"})
		} else {
			d.state.Playing, d.seen = true, h.now()
			h.send(d, map[string]any{"cmd": "play"})
		}
		return nil
	})
}

// freeze notes where the piece has got to and that it has stopped there.
func (d *device) freeze(now time.Time) {
	d.state.Pos, d.state.Playing, d.seen = d.pos(now), false, now
}

// pos carries the last reported position forward to now.
func (d *device) pos(now time.Time) float64 {
	p := d.state.Pos
	if d.state.Playing {
		p += now.Sub(d.seen).Seconds() * d.state.Speed
	}
	if d.state.Duration > 0 {
		p = math.Min(p, d.state.Duration)
	}
	return math.Round(p*100) / 100
}

// Pause stops where it is.
func (h *Hub) Pause(target, user string) error {
	return h.with(target, user, func(d *device, _ *Piece) error {
		d.freeze(h.now())
		h.send(d, map[string]any{"cmd": "pause"})
		return nil
	})
}

// Resume carries on from where it stopped.
func (h *Hub) Resume(target, user string) error {
	return h.with(target, user, func(d *device, _ *Piece) error {
		d.state.Playing, d.seen = true, h.now()
		h.send(d, map[string]any{"cmd": "play"})
		return nil
	})
}

// Stop ends the queue.
func (h *Hub) Stop(target, user string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	d, err := h.ready(target, user)
	if err != nil {
		return err
	}
	d.queue, d.index, d.state = nil, -1, State{Speed: 1, Volume: d.volume}
	h.send(d, map[string]any{"cmd": "stop"})
	h.push(d)
	return nil
}

// Next goes to the next piece of the queue (past the last, it stops).
func (h *Hub) Next(target, user string) error {
	return h.with(target, user, func(d *device, _ *Piece) error { h.step(d, +1, true); return nil })
}

// Prev goes back a piece (from the first, it starts again).
func (h *Hub) Prev(target, user string) error {
	return h.with(target, user, func(d *device, _ *Piece) error { h.step(d, -1, true); return nil })
}

// Seek goes to a time in the piece, in the piece's own seconds.
func (h *Hub) Seek(target, user string, t float64) error {
	return h.with(target, user, func(d *device, p *Piece) error {
		if t < 0 || math.IsNaN(t) || (p.Duration > 0 && t > p.Duration+1) {
			return fmt.Errorf("t must be within the piece (0 to %.0f seconds)", p.Duration)
		}
		d.state.Pos, d.seen = t, h.now()
		h.send(d, map[string]any{"cmd": "seek", "t": t})
		return nil
	})
}

// Transpose sets the key, in half steps from as written.
func (h *Hub) Transpose(target, user string, semitones int) error {
	return h.with(target, user, func(d *device, _ *Piece) error {
		if semitones < -12 || semitones > 12 {
			return errors.New("transpose is from −12 to 12 half steps")
		}
		d.transpose, d.state.Transpose = semitones, semitones
		h.send(d, map[string]any{"cmd": "set", "transpose": semitones})
		return nil
	})
}

// Speed sets how fast it plays, 1 being as written.
func (h *Hub) Speed(target, user string, x float64) error {
	return h.with(target, user, func(d *device, _ *Piece) error {
		if !(x >= 0.25 && x <= 2) {
			return errors.New("speed is from 0.25 to 2")
		}
		d.state.Pos, d.seen = d.pos(h.now()), h.now()
		d.speed, d.state.Speed = x, x
		h.send(d, map[string]any{"cmd": "set", "speed": x})
		return nil
	})
}

// Hands chooses which hands the device plays; the others are the player's own.
func (h *Hub) Hands(target, user string, play []int) error {
	return h.with(target, user, func(d *device, p *Piece) error {
		if err := handsOK(*p, play); err != nil {
			return err
		}
		d.hands = sorted(play)
		d.state.Hands = d.hands
		h.send(d, map[string]any{"cmd": "set", "hands": d.hands})
		return nil
	})
}

// Volume sets the device's own volume. It needs nothing to be playing.
func (h *Hub) Volume(target, user string, v int) error {
	if v < 0 || v > 127 {
		return errors.New("volume is from 0 to 127")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	d, err := h.ready(target, user)
	if err != nil {
		return err
	}
	d.volume, d.state.Volume = v, v
	h.send(d, map[string]any{"cmd": "set", "volume": v})
	h.push(d)
	return nil
}

// --- what the page sees -------------------------------------------------------------------------

func (h *Hub) page(d *device) PageState {
	s := PageState{Type: "state", Target: d.id, Kind: d.kind, Name: d.name, Ready: d.out != nil, Index: d.index,
		Count: len(d.queue), Volume: d.volume, Transpose: d.transpose, Speed: d.speed, Hands: []int{}, PlayingHands: []int{},
		Device: d.state.Device}
	if d.state.Error != nil {
		s.Error = *d.state.Error
	}
	p := d.current()
	if p == nil {
		return s
	}
	s.ID, s.Title, s.Movement, s.Composer, s.Performer, s.Roll = p.ID, p.Title, p.Movement, p.Composer, p.Performer, p.Roll
	s.Sheet, s.Len = p.Sheet, p.Duration
	if d.state.Piece != nil && *d.state.Piece == p.ID {
		s.Playing, s.Pos = d.state.Playing, d.pos(h.now())
		if d.state.Duration > 0 {
			s.Len = d.state.Duration
		}
	}
	if d.index+1 < len(d.queue) {
		s.NextTitle = d.queue[d.index+1].Title
	}
	if len(p.Hands) > 0 {
		s.Hands, s.PlayingHands = p.Hands, p.Hands
		if d.hands != nil {
			s.PlayingHands = d.hands
		}
	}
	return s
}

// push tells every subscriber of the device its state now. A subscriber that is not keeping up
// misses this one; the next is as good.
func (h *Hub) push(d *device) {
	s := h.page(d)
	if h.OnState != nil {
		h.OnState(d.owner, s)
	}
	for ch := range d.subs {
		select {
		case ch <- s:
		default:
		}
	}
}

// StateOf is a target's state now.
func (h *Hub) StateOf(target, user string) (PageState, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	d, err := h.find(target, user)
	if err != nil {
		return PageState{}, err
	}
	return h.page(d), nil
}

// Subscribe follows a target: its state now, then every change, until cancel.
func (h *Hub) Subscribe(target, user string) (<-chan PageState, func(), error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	d, err := h.find(target, user)
	if err != nil {
		return nil, nil, err
	}
	ch := make(chan PageState, 16)
	d.subs[ch] = true
	ch <- h.page(d)
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(d.subs, ch)
		if d.id != Grand && d.out == nil && len(d.subs) == 0 && h.devs[d.id] == d {
			delete(h.devs, d.id) // a browser that has gone, and nobody is watching it any more
		}
	}, nil
}
