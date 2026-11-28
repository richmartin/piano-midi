package main

import (
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"

	"piano/internal/hub"
	"piano/internal/library"
	"piano/internal/music"
	"piano/internal/scores"
	"piano/internal/smf"
)

// pieces is everything that can be played: the library's recordings and the scores that are ready.
type pieces struct {
	lib    *library.Library
	scores *scores.Store
}

func (p *pieces) Piece(id string) (hub.Piece, error) {
	if strings.HasPrefix(id, "score-") {
		rec, found := p.scores.Get(id)
		if !found {
			return hub.Piece{}, fmt.Errorf("no such work %q", id)
		}
		if rec.State != "ready" {
			return hub.Piece{}, fmt.Errorf("%s isn't ready to play yet", rec.Title)
		}
		out := hub.Piece{ID: id, Title: rec.Title, Composer: rec.Composer, Hands: rec.Hands, Sheet: rec.Sheet}
		if rec.Duration != nil {
			out.Duration = *rec.Duration
		}
		if rec.Done != nil { // when it was last performed: its notes are those of that performance
			out.Stamp = strconv.FormatFloat(*rec.Done, 'f', 3, 64)
		}
		return out, nil
	}
	_ = p.lib.Reload() // a republished library is seen at once; a bad one keeps the last good catalogue
	w, found := p.lib.Work(id)
	if !found {
		return hub.Piece{}, fmt.Errorf("no such work %q", id)
	}
	return hub.Piece{ID: id, Title: w.Title, Movement: w.Movement, Composer: w.ComposerShort, Performer: w.Performer,
		Roll: w.Roll, Duration: w.Duration}, nil
}

func (p *pieces) Events(id string) ([]music.Event, []int, float64, error) {
	if _, err := p.Piece(id); err != nil {
		return nil, nil, 0, err
	}
	path := ""
	if strings.HasPrefix(id, "score-") {
		perform, err := p.scores.Perform(id)
		if err != nil {
			return nil, nil, 0, err
		}
		if perform != nil {
			ev := music.Events(perform)
			return ev, music.HandsOf(perform), round2(music.Duration(ev)), nil
		}
		if path, err = p.scores.MidiPath(id); err != nil { // a handoff: only its MIDI file
			return nil, nil, 0, err
		}
	} else {
		w, _ := p.lib.Work(id)
		path = w.Path
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("the file of %q can't be read", id)
	}
	ev, _, err := smf.Load(data)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("%q can't be played: %v", id, err)
	}
	if !strings.HasPrefix(id, "score-") {
		// a recording's velocities are of no particular scale: put on MIDI's own before any
		// instrument gets them (music.Normalise). A score's, and a performance another app handed
		// over, are meant as they are.
		ev = music.Normalise(ev)
	}
	// the last thing that happens, not the end of the file: some files run on for minutes of silence
	return ev, nil, round2(music.Duration(ev)), nil
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
