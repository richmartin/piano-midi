package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"piano/internal/catalogue"
	"piano/internal/hub"
	"piano/internal/library"
)

// The panel beside the piano (a PyBadge on a serial line to pianod) browses the library and works
// the queue with the commands it has always sent pianod. The library and the queue live here now,
// so pianod forwards those commands as they came, less their "cmd", to POST /api/panel/<cmd> and
// relays the reply; the panel's code does not change. Each reply is therefore what pianod's own
// daemon answered: the same fields, the same shapes.
//
// What is about the instrument or the Pi (its volume, calibration, the loop station, wifi) never
// comes here: pianod answers that itself.

// panelOwner is whose favourites the panel's stars are: the piano's own, apart from each person's.
const panelOwner = "grand"

// pageBytes is how much of a list goes in one reply when the panel asks for it in pages: the badge
// drops any line over 4 KB, and pianod's own "ok" and "rid" travel in the same line.
const pageBytes = 3000

// stays is what the panel also sends but pianod must answer itself, so that a command forwarded
// by mistake is told where it belongs instead of looking like a misspelling.
var stays = map[string]bool{"status": true, "log": true, "volume": true, "panic": true, "mode": true, "sync": true,
	"perf_record": true, "perf_close_loop": true, "perf_take": true, "perf_play": true, "perf_overdub": true,
	"perf_undo": true, "perf_redo": true, "perf_clear": true, "perf_save": true,
	"calibrate": true, "calibrate_cancel": true, "calibrate_summary": true,
	"net": true, "wifi_scan": true, "wifi_join": true, "wifi_log": true}

// POST /api/panel/{cmd}: one of the panel's commands, forwarded by pianod. Always the grand.
func (s *Server) handlePanel(w http.ResponseWriter, r *http.Request) {
	if userID(r) != deviceUser {
		fail(w, &httpError{status: http.StatusForbidden, msg: "only the piano itself forwards its panel's commands"})
		return
	}
	name := chi.URLParam(r, "cmd")
	commands := s.panel()
	run, known := commands[name]
	if !known {
		if stays[name] {
			fail(w, notFound("%s is about the piano itself, not the library or the queue: pianod answers it itself", name))
			return
		}
		names := make([]string, 0, len(commands))
		for n := range commands {
			names = append(names, n)
		}
		sort.Strings(names)
		fail(w, notFound("unknown panel command %q (there are: %s)", name, strings.Join(names, ", ")))
		return
	}
	reply, err := run(r)
	if err != nil {
		fail(w, err)
		return
	}
	ok(w, reply)
}

// Every request may carry "rid", the panel's number for the request: pianod puts it on the reply
// it relays, and nothing here reads it. The other fields are the ones the panel sends, no more.
type (
	panelNone struct {
		RID any `json:"rid"`
	}
	// a list: all of it, or with "offset" the page from there; "compact" for rows instead of objects
	panelList struct {
		Offset  *int `json:"offset"`
		Compact any  `json:"compact"`
		RID     any  `json:"rid"`
	}
	panelListOf struct {
		Slug    *string `json:"slug"`
		Offset  *int    `json:"offset"`
		Compact any     `json:"compact"`
		RID     any     `json:"rid"`
	}
)

// flag reads a yes-or-no the way pianod did: the panel sends compact as 1 and shuffle as true or false.
func flag(name string, v any) (bool, error) {
	switch x := v.(type) {
	case nil:
		return false, nil
	case bool:
		return x, nil
	case float64:
		return x != 0, nil
	}
	return false, fmt.Errorf("%s must be true or false (or 1 or 0)", name)
}

func (s *Server) panel() map[string]command {
	// a list of works, as the panel asked for it
	works := func(offset *int, compact any, ws []library.Work, composer bool) (any, error) {
		items := make([]any, 0, len(ws))
		for _, w := range ws {
			items = append(items, brief(w, composer))
		}
		return listed(offset, compact, "works", items, workRow)
	}
	need := func(slug *string) error {
		if slug == nil || *slug == "" {
			return errors.New("slug is required")
		}
		return nil
	}
	plain := func(do func(target, user string) error) command {
		return func(r *http.Request) (any, error) {
			if _, err := read[panelNone](r, small); err != nil {
				return nil, err
			}
			return nil, do(hub.Grand, userID(r))
		}
	}
	return map[string]command{
		// --- browsing ---
		"composers": func(r *http.Request) (any, error) {
			req, err := read[panelList](r, small)
			if err != nil {
				return nil, err
			}
			cs := s.shelves().composers
			items := make([]any, 0, len(cs))
			for _, c := range cs {
				items = append(items, map[string]any{"name": c.Name, "slug": c.Slug, "short": c.Short, "first": c.First,
					"sort": c.Sort, "born": c.Born, "died": c.Died, "era": c.Era, "works": c.Works})
			}
			return listed(req.Offset, req.Compact, "composers", items, composerRow)
		},
		"works": func(r *http.Request) (any, error) {
			req, err := read[panelListOf](r, small)
			if err == nil {
				err = need(req.Slug)
			}
			if err != nil {
				return nil, err
			}
			ws, err := s.shelves().worksOf(*req.Slug)
			if err != nil {
				return nil, err
			}
			return works(req.Offset, req.Compact, ws, false)
		},
		"pianists": func(r *http.Request) (any, error) {
			req, err := read[panelList](r, small)
			if err != nil {
				return nil, err
			}
			_ = s.lib.Reload()
			ps := s.lib.Pianists()
			items := make([]any, 0, len(ps))
			for _, p := range ps {
				items = append(items, map[string]any{"name": p.Name, "slug": p.Slug, "short": p.Short,
					"born": p.Born, "died": p.Died, "works": p.Works})
			}
			return listed(req.Offset, req.Compact, "pianists", items, pianistRow)
		},
		"pianist_works": func(r *http.Request) (any, error) {
			req, err := read[panelListOf](r, small)
			if err == nil {
				err = need(req.Slug)
			}
			if err != nil {
				return nil, err
			}
			_ = s.lib.Reload()
			ws, err := s.lib.PianistWorks(*req.Slug)
			if err != nil {
				return nil, err
			}
			return works(req.Offset, req.Compact, ws, true)
		},
		"collection": func(r *http.Request) (any, error) {
			req, err := read[panelListOf](r, small)
			if err == nil {
				err = need(req.Slug)
			}
			if err != nil {
				return nil, err
			}
			_ = s.lib.Reload()
			ws, err := s.lib.Collection(*req.Slug)
			if err != nil {
				return nil, err
			}
			return works(req.Offset, req.Compact, ws, true)
		},
		"favourites": func(r *http.Request) (any, error) {
			req, err := read[panelList](r, small)
			if err != nil {
				return nil, err
			}
			return works(req.Offset, req.Compact, s.shelves().favourites(s.favs.list(panelOwner)), true)
		},
		// The takes recorded at the piano are files on the Pi and have not moved here: the server
		// has none to list, and says so in the shape the panel reads.
		"recordings": func(r *http.Request) (any, error) {
			req, err := read[panelList](r, small)
			if err != nil {
				return nil, err
			}
			return works(req.Offset, req.Compact, nil, false)
		},
		"shelves": func(r *http.Request) (any, error) {
			if _, err := read[panelNone](r, small); err != nil {
				return nil, err
			}
			v := s.shelves()
			named := 0
			for _, c := range v.composers {
				if c.Slug != catalogue.Unknown {
					named++
				}
			}
			return map[string]any{"composers": named, "pianists": len(s.lib.Pianists()),
				"favourites": len(v.favourites(s.favs.list(panelOwner))), "takes": 0,
				"collections": s.lib.Collections()}, nil
		},
		"fav": func(r *http.Request) (any, error) {
			req, err := read[struct {
				ID  string `json:"id"`
				RID any    `json:"rid"`
			}](r, small)
			if err != nil {
				return nil, err
			}
			if req.ID == "" {
				return nil, errors.New("id is required")
			}
			if _, err := s.pieces.Piece(req.ID); err != nil {
				return nil, err
			}
			on, err := s.favs.toggle(panelOwner, req.ID)
			return map[string]any{"fav": on}, err
		},

		// --- the queue and the transport ---
		"play": func(r *http.Request) (any, error) {
			// One of ids, slug (a composer), pianist, all; with shuffle if wanted. The first of them
			// that is there decides, in that order, as it did on pianod.
			req, err := read[struct {
				IDs     *[]string `json:"ids"`
				Slug    *string   `json:"slug"`
				Pianist *string   `json:"pianist"`
				All     any       `json:"all"`
				Shuffle any       `json:"shuffle"`
				RID     any       `json:"rid"`
			}](r, 1<<20)
			if err != nil {
				return nil, err
			}
			all, err := flag("all", req.All)
			if err != nil {
				return nil, err
			}
			shuffle, err := flag("shuffle", req.Shuffle)
			if err != nil {
				return nil, err
			}
			var ids []string
			var ws []library.Work
			switch {
			case req.IDs != nil:
				ids = *req.IDs
			case req.Slug != nil:
				ws, err = s.shelves().worksOf(*req.Slug)
			case req.Pianist != nil:
				_ = s.lib.Reload()
				ws, err = s.lib.PianistWorks(*req.Pianist)
			case all:
				ws = s.shelves().everything()
			default:
				return nil, errors.New("play needs ids, slug, pianist or all")
			}
			if err != nil {
				return nil, err
			}
			// A shelf is played for what of it is there: a work whose file never arrived is passed
			// over, as pianod passed over it, where an id asked for by name is refused.
			for _, w := range ws {
				if _, err := s.pieces.Piece(w.ID); err == nil {
					ids = append(ids, w.ID)
				}
			}
			if len(ids) == 0 {
				return nil, errors.New("nothing to play there")
			}
			return nil, s.hub.Play(hub.Grand, userID(r), ids, hub.PlayOptions{Shuffle: shuffle})
		},
		"toggle": plain(s.hub.Toggle), "pause": plain(s.hub.Pause), "resume": plain(s.hub.Resume),
		"stop": plain(s.hub.Stop), "next": plain(s.hub.Next), "prev": plain(s.hub.Prev),
		"seek": func(r *http.Request) (any, error) {
			req, err := read[struct {
				T   *float64 `json:"t"`
				RID any      `json:"rid"`
			}](r, small)
			if err != nil {
				return nil, err
			}
			if req.T == nil {
				return nil, errors.New("t is required: the time to go to, in seconds")
			}
			return nil, s.hub.Seek(hub.Grand, userID(r), *req.T)
		},
		"queue": func(r *http.Request) (any, error) {
			if _, err := read[panelNone](r, small); err != nil {
				return nil, err
			}
			titles, index, err := s.hub.Queue(hub.Grand, userID(r))
			return map[string]any{"queue": titles, "index": index}, err
		},

		// The queue's side of what pianod's state() told the panel. pianod puts its own side beside
		// it (mode, volume, midi_out, perf, calib, mic…) before it goes down the line.
		"state": func(r *http.Request) (any, error) {
			if _, err := read[panelNone](r, small); err != nil {
				return nil, err
			}
			st, err := s.hub.StateOf(hub.Grand, userID(r))
			if err != nil {
				return nil, err
			}
			fav := false
			for _, id := range s.favs.list(panelOwner) {
				fav = fav || (st.ID != "" && id == st.ID)
			}
			return map[string]any{"state": map[string]any{
				"id": orNull(st.ID), "title": orNull(st.Title), "movement": orNull(st.Movement),
				"composer": orNull(st.Composer), "performer": orNull(st.Performer), "roll": orNull(st.Roll),
				"fav": fav, "index": st.Index, "count": st.Count, "next_title": orNull(st.NextTitle),
				"works":   s.lib.Count() + len(s.scores.Ready()),
				"playing": st.Playing, "pos": math.Round(st.Pos*100) / 100, "len": math.Round(st.Len*10) / 10}}, nil
		},
	}
}

// orNull is a text the panel tests for being there: pianod sent null for none, not "".
func orNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// The panel asks for lists with "compact": rows of values in these orders instead of objects, about
// a third of the bytes and far fewer objects in its 192 KB of memory (badge layout.C_*, P_*, W_*).
var (
	composerRow = []string{"slug", "short", "first", "born", "died", "era", "works"}
	pianistRow  = []string{"slug", "name", "short", "born", "died", "works"}
	workRow     = []string{"id", "title", "movement", "performer", "duration", "composer"}
)

// brief is a work as a list shows it: its pianist (short) if it is a roll, its length if known,
// and its composer where the list is not one composer's own.
func brief(w library.Work, composer bool) map[string]any {
	out := map[string]any{"id": w.ID, "title": w.Title, "movement": orNull(w.Movement),
		"performer": orNull(w.PerformerShort), "duration": nil}
	if w.Duration > 0 {
		out["duration"] = w.Duration
	}
	if composer {
		out["composer"] = w.ComposerShort
	}
	return out
}

// listed is a list's reply: its items as objects or, compact, as rows; whole or the page asked for.
func listed(offset *int, compact any, key string, items []any, row []string) (any, error) {
	rows, err := flag("compact", compact)
	if err != nil {
		return nil, err
	}
	if offset != nil && *offset < 0 {
		return nil, errors.New("offset is where the page starts in the list: 0 or more")
	}
	if rows {
		for i, it := range items {
			fields, r := it.(map[string]any), make([]any, len(row))
			for j, name := range row {
				r[j] = fields[name] // (a field the item has not got is null, as it was)
			}
			items[i] = r
		}
	}
	return paged(offset, key, items), nil
}

// paged is all the items or, with an offset, the page from there that fits in pageBytes and where
// the next one starts ("next": null when that was the last). A page always carries at least one
// item, or a long one would never be got past.
func paged(offset *int, key string, items []any) map[string]any {
	if offset == nil {
		return map[string]any{key: items}
	}
	start := min(*offset, len(items))
	out, size := []any{}, 0
	for _, it := range items[start:] {
		n := pythonLength(mustJSON(it)) + 2
		if len(out) > 0 && size+n > pageBytes {
			break
		}
		out = append(out, it)
		size += n
	}
	var next *int
	if end := start + len(out); end < len(items) {
		next = &end
	}
	return map[string]any{key: out, "next": next}
}

// (an item is strings, numbers and nulls: it cannot fail to be written)
func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// pythonLength is how many bytes a JSON document (as Go writes it: no spaces) takes when Python's
// json.dumps writes it, which is how pianod sends it down the line to the panel: a space after
// every comma and colon, and every character outside ASCII as \uXXXX (two of them above U+FFFF).
// The pages are measured this way because the panel's 4 KB is a limit on that line, not on ours.
func pythonLength(doc []byte) int {
	n, inText := 0, false
	for i := 0; i < len(doc); {
		c := doc[i]
		switch {
		case inText && c == '\\': // an escape is the same two characters there (\uXXXX: the rest follow)
			n += 2
			i += 2
			continue
		case c == '"':
			inText = !inText
		case !inText && (c == ',' || c == ':'):
			n++
		case c >= utf8.RuneSelf:
			r, width := utf8.DecodeRune(doc[i:])
			n += 6
			if r > 0xFFFF {
				n += 6
			}
			i += width
			continue
		}
		n++
		i++
	}
	return n
}

// --- the library and the scores as one set of shelves ---

// panelShelves is what the panel browses: the library's composers with the scores that are ready
// filed among them, as pianod did when it held both (a score is a piece like any other).
type panelShelves struct {
	lib       *library.Library
	composers []library.Composer
	scores    map[string][]library.Work // by composer's slug, by title
	byID      map[string]library.Work
}

var (
	bracketed = regexp.MustCompile(`\s*\(.*?\)\s*`)
	notPlain  = regexp.MustCompile(`[^a-z0-9]+`)
)

func slugOf(s string) string {
	return strings.Trim(notPlain.ReplaceAllString(strings.ToLower(catalogue.AsciiFold(s)), "-"), "-")
}

// composerOf is the composer a score's composer means: the one the table of composers knows by
// that name, or else the best to be made of the name as written ("Zed Quist", "Quist, Zed").
func composerOf(name string) library.Composer {
	c, known := catalogue.Find(name)
	if !known {
		c, known = catalogue.FindByInitials(name)
	}
	if !known {
		plain := strings.TrimSpace(bracketed.ReplaceAllString(name, " "))
		family, first, comma := strings.Cut(plain, ",")
		if !comma {
			if i := strings.LastIndex(plain, " "); i >= 0 {
				first, family = plain[:i], plain[i+1:]
			}
		}
		family, first = strings.TrimSpace(family), strings.TrimSpace(first)
		c = catalogue.Composer{Slug: slugOf(family), Name: strings.TrimSpace(first + " " + family), First: first, Short: family}
	}
	out := library.Composer{Name: c.Name, Slug: c.Slug, Short: c.Short, First: c.First,
		Sort: strings.TrimSpace(strings.ToLower(catalogue.AsciiFold(c.Short + " " + c.First)))}
	if c.Born != 0 {
		out.Born = &c.Born
	}
	if c.Died != 0 {
		out.Died = &c.Died
	}
	if c.Era != "" {
		out.Era = &c.Era
	}
	if c.Slug == catalogue.Unknown {
		out.Sort = "~unknown" // as the librarian has it: after everybody with a name
	}
	return out
}

func (s *Server) shelves() *panelShelves {
	_ = s.lib.Reload() // a republished library is seen at once; a bad one keeps the last good catalogue
	v := &panelShelves{lib: s.lib, composers: s.lib.Composers(), scores: map[string][]library.Work{}, byID: map[string]library.Work{}}
	ready := s.scores.Ready()
	sort.Slice(ready, func(i, j int) bool {
		if ready[i].Title != ready[j].Title {
			return ready[i].Title < ready[j].Title
		}
		return ready[i].ID < ready[j].ID
	})
	for _, rec := range ready {
		who := composerOf(rec.Composer)
		at := -1
		for i, c := range v.composers {
			if c.Slug == who.Slug && (c.Name == who.Name || at < 0) {
				at = i
			}
		}
		if at >= 0 && v.composers[at].Name != who.Name {
			// somebody else has that slug (a name the table doesn't know, like another's): a shelf of their own
			for at = -1; at < 0; {
				who.Slug += "-x"
				at = -2
				for i, c := range v.composers {
					if c.Slug == who.Slug {
						at = -1
						if c.Name == who.Name {
							at = i
						}
						break
					}
				}
				if at == -2 {
					break
				}
			}
		}
		if at < 0 {
			at = sort.Search(len(v.composers), func(i int) bool { return comesBefore(who, v.composers[i]) })
			v.composers = append(v.composers, library.Composer{})
			copy(v.composers[at+1:], v.composers[at:])
			v.composers[at] = who
		}
		c := &v.composers[at]
		c.Works++
		w := library.Work{ID: rec.ID, Title: rec.Title, Composer: c.Name, ComposerShort: c.Short, ComposerSlug: c.Slug}
		if rec.Duration != nil {
			w.Duration = *rec.Duration
		}
		v.scores[c.Slug] = append(v.scores[c.Slug], w)
		v.byID[w.ID] = w
	}
	return v
}

// comesBefore is the catalogue's order of composers: by its sort key, the unknown composer last.
func comesBefore(a, b library.Composer) bool {
	if (a.Slug == catalogue.Unknown) != (b.Slug == catalogue.Unknown) {
		return b.Slug == catalogue.Unknown
	}
	if a.Sort != b.Sort {
		return a.Sort < b.Sort
	}
	return a.Slug < b.Slug
}

// worksOf is a composer's works: the library's recordings in its order, then their scores.
func (v *panelShelves) worksOf(slug string) ([]library.Work, error) {
	ws, err := v.lib.WorksOf(slug)
	if err != nil && v.scores[slug] == nil {
		return nil, err
	}
	return append(ws, v.scores[slug]...), nil
}

// everything is all that can be played, by composer (the name in full) and then title.
func (v *panelShelves) everything() []library.Work {
	ws := v.lib.Works()
	for _, w := range v.byID {
		ws = append(ws, w)
	}
	sort.SliceStable(ws, func(i, j int) bool {
		a, b := ws[i], ws[j]
		if a.Composer != b.Composer {
			return a.Composer < b.Composer
		}
		if a.Title != b.Title {
			return a.Title < b.Title
		}
		return a.ID < b.ID
	})
	return ws
}

// favourites is the starred works that are still there to play, in the order they were starred.
func (v *panelShelves) favourites(ids []string) []library.Work {
	out := []library.Work{}
	for _, id := range ids {
		w, found := v.byID[id]
		if !found {
			w, found = v.lib.Work(id)
		}
		if found {
			out = append(out, w)
		}
	}
	return out
}
