package main

import (
	"log"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
	"trellis"

	"piano/internal/hub"
	"piano/internal/library"
	"piano/internal/scores"
	"piano/internal/shelf"
)

// command is one POST /api/<name>: it reads its own strict request and returns the reply's fields.
type command func(r *http.Request) (any, error)

// Server is the piano server's HTTP face.
type Server struct {
	hub       *hub.Hub
	pieces    pieceSource
	commands  map[string]command
	lib       *library.Library
	favs      *favourites
	shelf     *shelf.Shelf
	scores    *scores.Store
	zeusReady bool // Zeus is configured: scores can be read and performed
	// "Ask the piano": the history of what was played and the way to the model (companion.go)
	ask *asking
}

// narrow keeps the two tokens that are not people to their own paths, whatever else is routed:
// pianod to its stream, its reports, the pieces it plays and the panel's API; another app to
// handing a performance over.
func narrow(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch userID(r) {
		case deviceUser:
			if !strings.HasPrefix(p, "/api/device/") && !strings.HasPrefix(p, "/api/pieces/") && !strings.HasPrefix(p, "/api/panel/") {
				fail(w, &httpError{status: http.StatusForbidden, msg: "the piano's token is for its own stream, reports, pieces and panel"})
				return
			}
		case appUser:
			if p != "/api/score_add" || r.Method != http.MethodPost {
				fail(w, &httpError{status: http.StatusForbidden, msg: "this token is for handing over a performance (POST /api/score_add) and nothing else"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) routes(r chi.Router) {
	r.Use(narrow)
	r.Get("/api/targets", s.handleTargets)
	r.Get("/api/events", s.handleEvents)
	r.Get("/api/device/stream", s.handleDeviceStream)
	r.Post("/api/device/report", s.handleDeviceReport)
	r.Get("/api/pieces/{id}/events", s.handlePieceEvents)
	r.Get("/api/score_page/{id}/{page}", s.handleScorePage)
	r.Post("/api/panel/{cmd}", s.handlePanel)
	r.Post("/api/{cmd}", s.handleCommand)
}

// changes is the commands that change what is kept (the ones worth a line in the log).
var changes = map[string]bool{"score_import": true, "score_upload": true, "score_add": true, "score_remove": true,
	"score_reimport": true, "score_refresh": true, "score_retry": true, "score_bar_write": true, "shelf_refresh": true}

// handleCommand runs POST /api/<name>. pianod's token is good for the device paths only.
func (s *Server) handleCommand(w http.ResponseWriter, r *http.Request) {
	if userID(r) == deviceUser {
		fail(w, &httpError{status: http.StatusForbidden, msg: "the piano's token is for its own stream, reports and pieces"})
		return
	}
	name := chi.URLParam(r, "cmd")
	if userID(r) == appUser && name != "score_add" {
		fail(w, &httpError{status: http.StatusForbidden, msg: "this token is for handing over a performance (score_add) and nothing else"})
		return
	}
	run, known := s.commands[name]
	if !known {
		names := make([]string, 0, len(s.commands))
		for n := range s.commands {
			names = append(names, n)
		}
		sort.Strings(names)
		fail(w, notFound("unknown command %q (there are: %s)", name, strings.Join(names, ", ")))
		return
	}
	reply, err := run(r)
	if changes[name] { // who changed what, and whether it worked: a score that has gone should not be a mystery
		outcome := "done"
		if err != nil {
			outcome = "refused: " + err.Error()
		}
		who := userID(r)
		if u := trellis.UserFromContext(r.Context()); u != nil && u.Username != "" {
			who = u.Username
		}
		log.Printf("%s by %s: %s", name, who, outcome)
	}
	if err != nil {
		fail(w, err)
		return
	}
	ok(w, reply)
}
