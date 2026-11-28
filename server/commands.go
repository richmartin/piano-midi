package main

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"piano/internal/bars"
	"piano/internal/library"
	"piano/internal/scores"
	"piano/internal/shelf"
	"piano/internal/sources"
)

// read decodes a command's request into its own struct, refusing anything else.
func read[T any](r *http.Request, limit int64) (T, error) {
	var req T
	err := decodeStrict(r, &req, limit)
	return req, err
}

const small = 64 << 10

type idOnly struct {
	ID string `json:"id"`
}

func needID(r *http.Request) (string, error) {
	req, err := read[idOnly](r, small)
	if err == nil && req.ID == "" {
		err = errors.New("id is required")
	}
	return req.ID, err
}

// barFault turns the bar editor itself failing (not installed, broken) into a 500: it is not the
// caller's mistake, and it must not look like one.
func barFault(err error) error {
	var f *bars.Fault
	if errors.As(err, &f) {
		return &httpError{status: http.StatusInternalServerError, msg: f.Message}
	}
	return err
}

// the commands about the library, the bookshelf and the scores (the transport ones are in play.go).
func (s *Server) content() map[string]command {
	type barReq struct {
		ID     string   `json:"id"`
		Part   string   `json:"part"`
		N      string   `json:"n"`
		Staves []string `json:"staves"`
	}
	bar := func(r *http.Request, staves bool) (barReq, error) {
		req, err := read[barReq](r, small)
		if err == nil && (req.ID == "" || req.Part == "" || req.N == "") {
			err = errors.New("id, part and n are required (n is the bar's number as the score prints it, as text)")
		}
		if err == nil && !staves && req.Staves != nil {
			err = errors.New(`unknown field "staves" (this takes id, n, part)`)
		}
		return req, err
	}
	return map[string]command{
		// --- the library ---
		"shelves": func(r *http.Request) (any, error) {
			if _, err := read[struct{}](r, small); err != nil {
				return nil, err
			}
			_ = s.lib.Reload()
			composers, pianists := s.lib.People()
			return map[string]any{"composers": composers, "pianists": pianists, "favourites": len(s.favs.list(userID(r))),
				"collections": s.lib.Collections()}, nil
		},
		"collection": func(r *http.Request) (any, error) {
			req, err := read[struct {
				Slug string `json:"slug"`
			}](r, small)
			if err != nil {
				return nil, err
			}
			ws, err := s.lib.Collection(req.Slug)
			return map[string]any{"works": briefs(ws)}, err
		},
		"favourites": func(r *http.Request) (any, error) {
			if _, err := read[struct{}](r, small); err != nil {
				return nil, err
			}
			works := []map[string]any{}
			for _, id := range s.favs.list(userID(r)) {
				if p, err := s.pieces.Piece(id); err == nil {
					works = append(works, map[string]any{"id": p.ID, "title": p.Title, "composer": p.Composer})
				}
			}
			return map[string]any{"works": works}, nil
		},
		"fav": func(r *http.Request) (any, error) {
			id, err := needID(r)
			if err != nil {
				return nil, err
			}
			if _, err := s.pieces.Piece(id); err != nil {
				return nil, err
			}
			on, err := s.favs.toggle(userID(r), id)
			return map[string]any{"fav": on}, err
		},

		// --- the bookshelf ---
		"score_search": func(r *http.Request) (any, error) {
			req, err := read[struct {
				Q string `json:"q"`
			}](r, small)
			if err != nil {
				return nil, err
			}
			return map[string]any{"results": sources.Search(req.Q, nil, sources.Get)}, nil
		},
		"shelf": func(r *http.Request) (any, error) {
			req, err := read[struct {
				Path []string `json:"path"`
			}](r, small)
			if err != nil {
				return nil, err
			}
			found, err := s.shelf.Browse(req.Path)
			if err != nil {
				return nil, err
			}
			// which of these are already on the piano, and how far along
			have := map[string]scores.Record{}
			for _, rec := range s.scores.List() {
				if rec.Ref != nil {
					if _, newer := have[rec.Source+"\n"+*rec.Ref]; !newer {
						have[rec.Source+"\n"+*rec.Ref] = rec
					}
				}
			}
			type owned struct {
				shelf.Item
				Have      *string `json:"have"`
				HaveState *string `json:"have_state"`
			}
			items := make([]owned, 0, len(found.Items))
			for _, it := range found.Items {
				o := owned{Item: it}
				if rec, ok := have[it.Source+"\n"+it.Ref]; ok {
					o.Have, o.HaveState = &rec.ID, &rec.State
				}
				items = append(items, o)
			}
			return map[string]any{"path": found.Path, "nodes": found.Nodes, "items": items, "total": found.Total,
				"sources": s.shelf.Sources()}, nil
		},
		"shelf_refresh": func(r *http.Request) (any, error) {
			req, err := read[struct {
				Source *string `json:"source"`
			}](r, small)
			if err != nil {
				return nil, err
			}
			only := ""
			if req.Source != nil {
				src, known := sources.Plugin(*req.Source)
				if !known || !src.Listed() {
					return nil, fmt.Errorf("no such source %q to gather from", *req.Source)
				}
				only = *req.Source
			}
			go func() { _, _ = s.shelf.Refresh(only) }() // minutes of fetching: the page asks again for how it went
			return map[string]any{"sources": s.shelf.Sources()}, nil
		},

		// --- the scores ---
		"scores": func(r *http.Request) (any, error) {
			if _, err := read[struct{}](r, small); err != nil {
				return nil, err
			}
			return map[string]any{"scores": s.scores.List(), "pipeline": s.zeusReady}, nil
		},
		"score_import": func(r *http.Request) (any, error) {
			req, err := read[struct {
				Item     *map[string]any `json:"item"`
				Timing   *float64        `json:"timing"` // how far its first performance bends (0 to 3); left out: Zeus's choice
				Dynamics *float64        `json:"dynamics"`
			}](r, 1<<20)
			if err != nil {
				return nil, err
			}
			if req.Item == nil {
				return nil, errors.New("item is required: a result of score_search or of the shelf")
			}
			it := itemOf(*req.Item)
			it.Timing, it.Dynamics = req.Timing, req.Dynamics
			rec, err := s.scores.AddItem(it)
			return map[string]any{"score": rec}, err
		},
		"score_upload": func(r *http.Request) (any, error) {
			req, err := read[struct {
				Name     string   `json:"name"`
				DataB64  string   `json:"data_b64"`
				Title    string   `json:"title"`
				Composer string   `json:"composer"`
				Page     string   `json:"page"`
				Layout   string   `json:"layout"` // what the page holds: piano, solo-with-piano, or left out
				Timing   *float64 `json:"timing"`
				Dynamics *float64 `json:"dynamics"`
			}](r, 60<<20)
			if err != nil {
				return nil, err
			}
			if req.Name == "" || req.DataB64 == "" {
				return nil, errors.New("name and data_b64 are required")
			}
			data, err := base64.StdEncoding.DecodeString(req.DataB64)
			if err != nil {
				return nil, errors.New("data_b64 is not base64")
			}
			rec, err := s.scores.AddUpload(req.Name, data, scores.Item{Title: req.Title, Composer: req.Composer, Page: req.Page, Layout: req.Layout,
				Timing: req.Timing, Dynamics: req.Dynamics})
			return map[string]any{"score": rec}, err
		},
		"score_add": func(r *http.Request) (any, error) { // a performance made elsewhere (Saxy's "Keep on the piano")
			req, err := read[struct {
				Title       string               `json:"title"`
				Composer    string               `json:"composer"`
				Detail      string               `json:"detail"`
				Source      scores.HandoffSource `json:"source"`
				Performance any                  `json:"performance"`
				MidiB64     string               `json:"midi_b64"`
				MusicXMLB64 string               `json:"musicxml_b64"`
			}](r, 60<<20)
			if err != nil {
				return nil, err
			}
			midi, err := base64.StdEncoding.DecodeString(req.MidiB64)
			if err != nil || len(midi) == 0 {
				return nil, errors.New("midi_b64 is required: the performance as a MIDI file, base64")
			}
			var xml []byte
			if req.MusicXMLB64 != "" {
				if xml, err = base64.StdEncoding.DecodeString(req.MusicXMLB64); err != nil {
					return nil, errors.New("musicxml_b64 is not base64")
				}
			}
			rec, err := s.scores.AddReady(scores.Handoff{Title: req.Title, Composer: req.Composer, Detail: req.Detail,
				Source: req.Source, Performance: req.Performance}, midi, xml)
			return map[string]any{"id": rec.ID, "score": rec}, err
		},
		"score_retry": func(r *http.Request) (any, error) {
			id, err := needID(r)
			if err != nil {
				return nil, err
			}
			rec, err := s.scores.Retry(id)
			return map[string]any{"score": rec}, err
		},
		"score_reimport": func(r *http.Request) (any, error) { // read the stored file again, perhaps described afresh
			req, err := read[struct {
				ID     string  `json:"id"`
				Layout *string `json:"layout"`
			}](r, small)
			if err == nil && req.ID == "" {
				err = errors.New("id is required")
			}
			if err != nil {
				return nil, err
			}
			rec, err := s.scores.Reimport(req.ID, req.Layout)
			return map[string]any{"score": rec}, err
		},
		"score_refresh": func(r *http.Request) (any, error) {
			req, err := read[struct {
				ID         string   `json:"id"`
				Style      *string  `json:"style"`
				TempoScale *float64 `json:"tempo_scale"`
				PianoParts []string `json:"piano_parts"`
				Timing     *float64 `json:"timing"`
				Dynamics   *float64 `json:"dynamics"`
			}](r, small)
			if err != nil {
				return nil, err
			}
			if req.ID == "" {
				return nil, errors.New("id is required")
			}
			rec, err := s.scores.Refresh(req.ID, scores.Ask{Style: req.Style, TempoScale: req.TempoScale, PianoParts: req.PianoParts,
				Timing: req.Timing, Dynamics: req.Dynamics})
			return map[string]any{"score": rec}, err
		},
		"score_remove": func(r *http.Request) (any, error) {
			id, err := needID(r)
			if err != nil {
				return nil, err
			}
			return nil, s.scores.Remove(id)
		},
		"score_sheet": func(r *http.Request) (any, error) {
			id, err := needID(r)
			if err != nil {
				return nil, err
			}
			return s.scores.Sheet(id)
		},
		"score_bar": func(r *http.Request) (any, error) {
			req, err := bar(r, false)
			if err != nil {
				return nil, err
			}
			got, err := s.scores.Bar(req.ID, req.Part, req.N)
			return got, barFault(err)
		},
		"score_bar_preview": func(r *http.Request) (any, error) {
			req, err := bar(r, true)
			if err != nil {
				return nil, err
			}
			got, err := s.scores.BarPreview(req.ID, req.Part, req.N, req.Staves)
			return got, barFault(err)
		},
		"score_bar_write": func(r *http.Request) (any, error) {
			req, err := bar(r, true)
			if err != nil {
				return nil, err
			}
			got, err := s.scores.BarWrite(req.ID, req.Part, req.N, req.Staves)
			return got, barFault(err)
		},
	}
}

func briefs(ws []library.Work) []map[string]any {
	out := make([]map[string]any, 0, len(ws))
	for _, w := range ws {
		out = append(out, map[string]any{"id": w.ID, "title": w.Title, "composer": w.ComposerShort})
	}
	return out
}

// itemOf reads a search or shelf result as the page sends it back: only what an import needs is
// taken (the page sends the whole row, filing and all).
func itemOf(m map[string]any) scores.Item {
	str := func(k string) string { v, _ := m[k].(string); return v }
	it := scores.Item{Title: str("title"), Composer: str("composer"), Detail: str("detail"), Source: str("source"),
		Ref: str("ref"), Page: str("page"), Licence: str("licence"), Formats: map[string]string{}}
	// what a source says its score is for tells what its printed page holds (it matters for the
	// sources that come as PDF: Zeus's reader is told, and says when a part is missing)
	switch inst := strings.ToLower(str("instrument")); {
	case inst == "piano":
		it.Layout = "piano"
	case strings.Contains(inst, " and piano"):
		it.Layout = "solo-with-piano"
	}
	if f, ok := m["formats"].(map[string]any); ok {
		for k, v := range f {
			if u, ok := v.(string); ok {
				it.Formats[k] = u
			}
		}
	}
	return it
}

// GET /api/score_page/{id}/{n}.png : a page of the print as Zeus read it, for the bar editor.
func (s *Server) handleScorePage(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(strings.TrimSuffix(chi.URLParam(r, "page"), ".png"))
	if err != nil || !strings.HasSuffix(chi.URLParam(r, "page"), ".png") {
		fail(w, notFound("not found"))
		return
	}
	path, found := s.scores.PagePath(chi.URLParam(r, "id"), n)
	if !found {
		fail(w, notFound("not found"))
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, path)
}
