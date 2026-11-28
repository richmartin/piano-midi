package main

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"time"

	"piano/internal/companion"
	"piano/internal/history"
	"piano/internal/hub"
	"piano/internal/library"
	"piano/internal/zeus"
)

// asking is what "Ask the piano" stands on: what was played lately, and the way to the model.
type asking struct {
	history *history.History
	zeus    companion.Zeus // nil: Zeus is not set up, and the companion says so
}

// newAsking starts keeping the history of what the hub plays (under dataDir/history), so it must
// be called before anything connects to the hub.
func newAsking(dataDir string, z *zeus.Client, h *hub.Hub) *asking {
	a := &asking{history: history.New(filepath.Join(dataDir, "history"), time.Now)}
	h.OnState = func(owner string, st hub.PageState) {
		a.history.Tick(owner, st.Target, history.State{ID: st.ID, Title: st.Title, Composer: st.Composer,
			Playing: st.Playing, Pos: st.Pos, Len: st.Len, Speed: st.Speed})
	}
	if z.Ready() {
		a.zeus = companion.Asker(z)
	}
	return a
}

// everything the companion can choose from: the library's recordings, and the scores that are
// ready to play (those have no measurements; they are found by composer, title and length).
func (s *Server) choosable() companion.Library {
	_ = s.lib.Reload() // a republished library is seen at once; a bad one keeps the last good catalogue
	lib := companion.Library{Works: s.lib.Works(), Composers: s.lib.Composers()}
	if s.scores != nil {
		for _, rec := range s.scores.List() {
			if rec.State != "ready" {
				continue
			}
			w := library.Work{ID: rec.ID, Title: rec.Title, Composer: rec.Composer, ComposerShort: rec.Composer}
			if rec.Duration != nil {
				w.Duration = *rec.Duration
			}
			lib.Works = append(lib.Works, w)
		}
	}
	return lib
}

// How many listens the companion looks back over (pianod's number).
const heardLately = 40

// the command of "Ask the piano": POST /api/companion.
func (s *Server) companion() map[string]command {
	return map[string]command{
		// {probe: true} -> {ready}: whether there is a companion to ask.
		// {messages: [{role: "user"|"assistant", text, ids?}, …], target?} -> {reply, action, works, error?}:
		// a turn of the conversation, which the browser keeps and sends whole. It is slow: two calls
		// to Zeus. When the answer is to play, it is played on target (the grand unless said); if
		// that can't be done the works come back as a suggestion, with error saying why.
		"companion": func(r *http.Request) (any, error) {
			req, err := read[struct {
				Messages []companion.Message `json:"messages"`
				Target   string              `json:"target"`
				Probe    bool                `json:"probe"`
			}](r, 256<<10)
			if err != nil {
				return nil, err
			}
			if req.Probe {
				return map[string]any{"ready": s.ask.zeus != nil}, nil
			}
			if s.ask.zeus == nil {
				return nil, &httpError{status: http.StatusServiceUnavailable, msg: "the companion isn't set up (no ZEUS_URL/ZEUS_TOKEN)"}
			}
			if len(req.Messages) == 0 {
				return nil, errors.New(`messages is required: the conversation so far, each {role: "user" or "assistant", text, ids?}, ` +
					`the last of them the listener's`)
			}
			for i, m := range req.Messages {
				if m.Role != "user" && m.Role != "assistant" {
					return nil, fmt.Errorf(`messages[%d].role is %q: it is "user" (the listener) or "assistant" (the companion)`, i, m.Role)
				}
			}
			target, user := req.Target, userID(r)
			if target == "" {
				target = hub.Grand
			}
			now, err := s.hub.StateOf(target, user)
			if err != nil {
				return nil, err // not theirs to play on: said before the model is asked anything
			}
			reply, err := companion.Turn(s.choosable(), req.Messages, s.favs.list(user), s.ask.history.Heard(user, heardLately),
				companion.Now{Playing: now.Playing, Title: now.Title, Composer: now.Composer}, s.ask.zeus)
			var unable *companion.Error
			if errors.As(err, &unable) { // Zeus's failure, not the caller's mistake
				return nil, &httpError{status: http.StatusBadGateway, msg: "the companion is unavailable: " + unable.Msg}
			}
			if err != nil {
				return nil, err
			}
			if reply.Action == "play" {
				ids := make([]string, 0, len(reply.Works))
				for _, w := range reply.Works {
					ids = append(ids, w.ID)
				}
				if err := s.hub.Play(target, user, ids, hub.PlayOptions{}); err != nil {
					reply.Action, reply.Error = "suggest", err.Error()
				}
			}
			return reply, nil
		},
	}
}
