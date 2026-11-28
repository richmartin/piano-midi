package main

import (
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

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
}

func (s *Server) routes(r chi.Router) {
	r.Get("/api/targets", s.handleTargets)
	r.Get("/api/events", s.handleEvents)
	r.Get("/api/device/stream", s.handleDeviceStream)
	r.Post("/api/device/report", s.handleDeviceReport)
	r.Get("/api/pieces/{id}/events", s.handlePieceEvents)
	r.Get("/api/score_page/{id}/{page}", s.handleScorePage)
	r.Post("/api/{cmd}", s.handleCommand)
}

// handleCommand runs POST /api/<name>. pianod's token is good for the device paths only.
func (s *Server) handleCommand(w http.ResponseWriter, r *http.Request) {
	if userID(r) == deviceUser {
		fail(w, &httpError{status: http.StatusForbidden, msg: "the piano's token is for its own stream, reports and pieces"})
		return
	}
	name := chi.URLParam(r, "cmd")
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
	if err != nil {
		fail(w, err)
		return
	}
	ok(w, reply)
}
