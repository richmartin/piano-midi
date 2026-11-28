package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"piano/internal/hub"
	"piano/internal/music"
)

// pieceSource is everything playable: the recordings of the library and the scores.
type pieceSource interface {
	Piece(id string) (hub.Piece, error)
	Events(id string) (events []music.Event, hands []int, duration float64, err error)
}

const heartbeat = 15 * time.Second // keeps proxies from closing a quiet event stream

// who a device request is from: pianod (the grand, no owner) or a signed-in user's browser.
func (s *Server) deviceOwner(r *http.Request, device string) (owner string, err error) {
	u := userID(r)
	if u == appUser {
		return "", &httpError{status: http.StatusForbidden, msg: "this token is for handing over a performance and nothing else"}
	}
	if u == deviceUser {
		if device != hub.Grand {
			return "", &httpError{status: http.StatusForbidden, msg: "the piano's token is for the grand alone"}
		}
		return "", nil
	}
	if device == hub.Grand {
		return "", &httpError{status: http.StatusForbidden, msg: "only the piano itself connects as the grand"}
	}
	return u, nil
}

// GET /api/device/stream?device=&kind=&name= : a device's commands, as server-sent events.
func (s *Server) handleDeviceStream(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	for k := range q {
		if k != "device" && k != "kind" && k != "name" {
			fail(w, errors.New("unknown parameter "+k+" (this takes device, kind, name)"))
			return
		}
	}
	owner, err := s.deviceOwner(r, q.Get("device"))
	if err != nil {
		fail(w, err)
		return
	}
	cmds, done, err := s.hub.Connect(q.Get("device"), q.Get("kind"), q.Get("name"), owner)
	if err != nil {
		fail(w, err)
		return
	}
	defer done()
	send, can := sse(w)
	if !can {
		return
	}
	tick := time.NewTicker(heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case b, open := <-cmds:
			if !open || !send(b) { // replaced by a newer connection of the same device, or gone
				return
			}
		case <-tick.C: // a comment line: it keeps the stream open and is no command
			if _, err := w.Write([]byte(": still here\n\n")); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}
}

// POST /api/device/report {device, seq, state}
func (s *Server) handleDeviceReport(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Device string     `json:"device"`
		Seq    int        `json:"seq"`
		State  *hub.State `json:"state"`
	}
	if err := decodeStrict(r, &req, 64<<10); err != nil {
		fail(w, err)
		return
	}
	if req.Device == "" || req.State == nil {
		fail(w, errors.New("device and state are required"))
		return
	}
	owner, err := s.deviceOwner(r, req.Device)
	if err == nil {
		err = s.hub.Report(req.Device, owner, *req.State)
	}
	if err != nil {
		fail(w, err)
		return
	}
	ok(w, nil)
}

// GET /api/pieces/{id}/events : a piece as timed events, for a device to play.
func (s *Server) handlePieceEvents(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	events, hands, duration, err := s.pieces.Events(id)
	if err != nil {
		fail(w, notFound("%v", err))
		return
	}
	if hands == nil {
		hands = []int{}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, max-age=60")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "duration": duration, "hands": hands, "events": events})
}

// GET /api/targets : where this user can play.
func (s *Server) handleTargets(w http.ResponseWriter, r *http.Request) {
	ok(w, map[string]any{"targets": s.hub.Targets(userID(r))})
}

// GET /api/events?target= : a target's state, now and at every change.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	target := r.URL.Query().Get("target")
	if target == "" {
		target = hub.Grand
	}
	states, cancel, err := s.hub.Subscribe(target, userID(r))
	if err != nil {
		fail(w, notFound("%v", err))
		return
	}
	defer cancel()
	send, can := sse(w)
	if !can {
		return
	}
	tick := time.NewTicker(heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case st := <-states:
			b, _ := json.Marshal(st)
			if !send(b) {
				return
			}
		case <-tick.C:
			if !send([]byte(`{"type":"ping"}`)) {
				return
			}
		}
	}
}

// The transport commands: POST /api/<name> {target?, …}. target is the grand unless said.
func (s *Server) transport() map[string]command {
	type onTarget struct {
		Target string `json:"target"`
	}
	t := func(v string) string {
		if v == "" {
			return hub.Grand
		}
		return v
	}
	simple := func(do func(target, user string) error) command {
		return func(r *http.Request) (any, error) {
			var req onTarget
			if err := decodeStrict(r, &req, 4<<10); err != nil {
				return nil, err
			}
			return nil, do(t(req.Target), userID(r))
		}
	}
	return map[string]command{
		"status": func(r *http.Request) (any, error) { // a target's state now (the page follows /api/events instead)
			var req onTarget
			if err := decodeStrict(r, &req, 4<<10); err != nil {
				return nil, err
			}
			st, err := s.hub.StateOf(t(req.Target), userID(r))
			return map[string]any{"state": st}, err
		},
		"toggle": simple(s.hub.Toggle), "pause": simple(s.hub.Pause), "resume": simple(s.hub.Resume),
		"stop": simple(s.hub.Stop), "next": simple(s.hub.Next), "prev": simple(s.hub.Prev),
		"play": func(r *http.Request) (any, error) {
			var req struct {
				Target    string   `json:"target"`
				IDs       []string `json:"ids"`
				ID        string   `json:"id"`
				All       bool     `json:"all"` // the whole library
				Shuffle   bool     `json:"shuffle"`
				Transpose *int     `json:"transpose"`
				Speed     *float64 `json:"speed"`
				Hands     []int    `json:"hands"`
			}
			if err := decodeStrict(r, &req, 1<<20); err != nil {
				return nil, err
			}
			if req.ID != "" {
				req.IDs = append([]string{req.ID}, req.IDs...)
			}
			if req.All {
				if s.lib == nil || len(req.IDs) > 0 {
					return nil, errors.New("all plays the whole library: give it without ids")
				}
				req.IDs = s.lib.All()
			}
			return nil, s.hub.Play(t(req.Target), userID(r), req.IDs,
				hub.PlayOptions{Shuffle: req.Shuffle, Transpose: req.Transpose, Speed: req.Speed, Hands: req.Hands})
		},
		"seek": func(r *http.Request) (any, error) {
			var req struct {
				Target string   `json:"target"`
				T      *float64 `json:"t"`
			}
			if err := decodeStrict(r, &req, 4<<10); err != nil {
				return nil, err
			}
			if req.T == nil {
				return nil, errors.New("t is required: the time to go to, in seconds")
			}
			return nil, s.hub.Seek(t(req.Target), userID(r), *req.T)
		},
		"volume": func(r *http.Request) (any, error) {
			var req struct {
				Target string `json:"target"`
				V      *int   `json:"v"`
			}
			if err := decodeStrict(r, &req, 4<<10); err != nil {
				return nil, err
			}
			if req.V == nil {
				return nil, errors.New("v is required: the volume, 0 to 127")
			}
			return nil, s.hub.Volume(t(req.Target), userID(r), *req.V)
		},
		"transpose": func(r *http.Request) (any, error) {
			var req struct {
				Target    string `json:"target"`
				Semitones *int   `json:"semitones"`
			}
			if err := decodeStrict(r, &req, 4<<10); err != nil {
				return nil, err
			}
			if req.Semitones == nil {
				return nil, errors.New("semitones is required: half steps from as written, −12 to 12")
			}
			return nil, s.hub.Transpose(t(req.Target), userID(r), *req.Semitones)
		},
		"speed": func(r *http.Request) (any, error) {
			var req struct {
				Target string   `json:"target"`
				X      *float64 `json:"x"`
			}
			if err := decodeStrict(r, &req, 4<<10); err != nil {
				return nil, err
			}
			if req.X == nil {
				return nil, errors.New("x is required: the speed, 0.25 to 2 (1 is as written)")
			}
			return nil, s.hub.Speed(t(req.Target), userID(r), *req.X)
		},
		"hands": func(r *http.Request) (any, error) {
			var req struct {
				Target string `json:"target"`
				Play   []int  `json:"play"`
			}
			if err := decodeStrict(r, &req, 4<<10); err != nil {
				return nil, err
			}
			return nil, s.hub.Hands(t(req.Target), userID(r), req.Play)
		},
	}
}
