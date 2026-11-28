// Package companion is "Ask the piano": talk to the piano about what to play.
//
// Every model call goes through Zeus (the fleet's AI gateway: /ai/v1/chat, the model Zeus's
// choice). Zeus's chat has no tool use, so a turn is two calls with the searching done here, in
// code, between them:
//
//  1. plan:   the conversation -> a search (composers, era, key, dates, length, an energy and a
//     darkness to aim for, an order) or none
//  2. reply:  the conversation + a shortlist of at most Shortlist works found by that search (with
//     their measurements), the favourites and what was played lately ->
//     {reply, action, ids}; the ids must come from what it was shown
//
// Then the server does the action (play). The browser keeps the conversation and sends it each
// turn, so nothing is held here between turns.
package companion

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"math/rand"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	fold "piano/internal/catalogue"
	"piano/internal/history"
	"piano/internal/library"
	"piano/internal/zeus"
)

const (
	Timeout     = 90 * time.Second // for each of the two calls
	Turns       = 10               // conversation turns sent back to the model
	Shortlist   = 12
	ListMax     = 30  // when the user asks for a list
	Recent      = 15  // recently heard: left out of suggestions unless asked for
	Temperature = 0.4 // a little freedom in the words, little in the choosing
)

// Error is the companion being unable to answer, in words for the person who asked.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

// ErrNothingSaid: a turn must end with something the listener said.
var ErrNothingSaid = errors.New("say something")

// Zeus asks the model one question and gives back the JSON object it answered with.
type Zeus func(prompt, system string, schema map[string]any) (map[string]any, error)

var wrapped = regexp.MustCompile(`(?s)\{.*\}`)

// Asker is Zeus for real. A person is watching the dots while it thinks, so every call is
// interactive.
func Asker(c *zeus.Client) Zeus {
	if c.HTTP == nil {
		c = &zeus.Client{URL: c.URL, Token: c.Token, HTTP: &http.Client{Timeout: Timeout}}
	}
	return func(prompt, system string, schema map[string]any) (map[string]any, error) {
		temperature := Temperature
		text, err := c.Chat(zeus.ChatRequest{Prompt: prompt, System: system, Schema: schema, Temperature: &temperature}, zeus.Interactive)
		if err != nil {
			log.Printf("companion: zeus: %v", err)
			var refused *zeus.Refused
			var outage *zeus.Outage
			var gone *zeus.JobGone
			switch {
			case errors.As(err, &refused):
				return nil, &Error{fmt.Sprintf("the AI service said %d", refused.Status)}
			case errors.As(err, &outage) && outage.Status != 0:
				return nil, &Error{fmt.Sprintf("the AI service said %d", outage.Status)}
			case errors.As(err, &gone):
				return nil, &Error{"the AI service said 404"}
			}
			return nil, &Error{"the AI service didn't answer"}
		}
		var out map[string]any
		if json.Unmarshal([]byte(text), &out) == nil && out != nil {
			return out, nil
		}
		if m := wrapped.FindString(text); m != "" { // a model that wrapped its JSON in prose
			if json.Unmarshal([]byte(m), &out) == nil && out != nil {
				return out, nil
			}
		}
		log.Printf("companion: not JSON: %.300s", text)
		return nil, &Error{"the AI's answer didn't make sense"}
	}
}

// --- the library, as the companion sees it ------------------------------------------------------

func folded(s string) string { return strings.ToLower(fold.AsciiFold(s)) }

// Library is the works to choose among and the composers they are by (for their dates and era).
type Library struct {
	Works     []library.Work
	Composers []library.Composer
}

// entry is a work with its composer's dates; 0 and "" where the catalogue does not know.
type entry struct {
	library.Work
	born, died int
	era        string
}

// catalogue is the works with the measurements scaled to compare.
type catalogue struct {
	works     []*entry
	byID      map[string]*entry
	z         map[string]map[string]float64 // measurement -> work id -> its z-score, for moods
	composers int
}

func stat(w *entry, k string) *float64 {
	s := w.Stats
	if s == nil {
		return nil
	}
	switch k {
	case "npm":
		return s.NPM
	case "vel":
		return s.Vel
	case "pitch":
		return s.Pitch
	case "poly":
		return s.Poly
	}
	return nil
}

func newCatalogue(lib Library) *catalogue {
	who := map[string]library.Composer{}
	for _, c := range lib.Composers {
		who[c.Slug] = c
	}
	c := &catalogue{byID: map[string]*entry{}, z: map[string]map[string]float64{}}
	slugs := map[string]bool{}
	for _, w := range lib.Works {
		e := &entry{Work: w}
		if by, known := who[w.ComposerSlug]; known {
			if by.Born != nil {
				e.born = *by.Born
			}
			if by.Died != nil {
				e.died = *by.Died
			}
			if by.Era != nil {
				e.era = *by.Era
			}
		}
		c.works = append(c.works, e)
		c.byID[w.ID] = e
		slugs[w.ComposerSlug] = true
	}
	c.composers = len(slugs)
	for _, k := range []string{"npm", "vel", "pitch", "poly"} {
		var xs []float64
		for _, w := range c.works {
			if v := stat(w, k); v != nil {
				xs = append(xs, *v)
			}
		}
		if len(xs) < 2 {
			continue
		}
		mean, sd := 0.0, 0.0
		for _, x := range xs {
			mean += x
		}
		mean /= float64(len(xs))
		for _, x := range xs {
			sd += (x - mean) * (x - mean)
		}
		if sd = math.Sqrt(sd / float64(len(xs))); sd == 0 {
			sd = 1
		}
		c.z[k] = map[string]float64{}
		for _, w := range c.works {
			if v := stat(w, k); v != nil {
				c.z[k][w.ID] = (*v - mean) / sd
			}
		}
	}
	return c
}

// energy is how driving a work is, about −2 (calm) to 2; nothing for a work that was not measured.
func (c *catalogue) energy(w *entry) (float64, bool) {
	npm, measured := c.z["npm"][w.ID]
	if !measured {
		return 0, false
	}
	return 0.6*npm + 0.25*c.z["vel"][w.ID] + 0.15*c.z["poly"][w.ID], true
}

// darkness is how dark and brooding: a minor key that fits well, low on the keyboard, slow.
func (c *catalogue) darkness(w *entry) (float64, bool) {
	if w.Stats == nil {
		return 0, false
	}
	measured := false
	for _, of := range c.z {
		if _, has := of[w.ID]; has {
			measured = true
		}
	}
	if !measured {
		return 0, false
	}
	minor := -1.0
	if strings.HasSuffix(w.Stats.Key, "minor") {
		minor = 1
	}
	if w.Stats.Keyfit != nil && *w.Stats.Keyfit != 0 {
		minor *= *w.Stats.Keyfit
	} else {
		minor *= 0.5
	}
	return 0.9*minor - 0.4*c.z["pitch"][w.ID] - 0.2*c.z["npm"][w.ID], true
}

// plan is the search the model asked for, as much of it as is of the right kind: the schema asks
// for these, but what a model sends is its own affair, and a filter that makes no sense is none.
type plan struct {
	search                                bool
	composers, eras, titleWords           []string
	mode, order                           string
	after, before, minMinutes, maxMinutes float64 // 0: not asked for
	energy, darkness                      *float64
	favouritesOnly, includeRecent, list   bool
}

func truthy(v any) bool {
	switch v := v.(type) {
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return false
}

func readPlan(q map[string]any) plan {
	strs := func(k string) []string {
		var out []string
		list, _ := q[k].([]any)
		for _, v := range list {
			if s, ok := v.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	num := func(k string) float64 { v, _ := q[k].(float64); return v }
	aim := func(k string) *float64 {
		if v, ok := q[k].(float64); ok {
			return &v
		}
		return nil
	}
	p := plan{search: true, composers: strs("composers"), eras: strs("eras"), titleWords: strs("title_words"),
		after: num("composed_after"), before: num("composed_before"), minMinutes: num("min_minutes"),
		maxMinutes: num("max_minutes"), energy: aim("energy"), darkness: aim("darkness"),
		favouritesOnly: truthy(q["favourites_only"]), includeRecent: truthy(q["include_recent"]), list: truthy(q["wants_list"])}
	if v, said := q["search"]; said {
		p.search = truthy(v)
	}
	p.mode, _ = q["mode"].(string)
	if p.order, _ = q["order"].(string); p.order == "" {
		p.order = "relevance"
	}
	return p
}

func keep(ws []*entry, ok func(*entry) bool) []*entry {
	out := []*entry{}
	for _, w := range ws {
		if ok(w) {
			out = append(out, w)
		}
	}
	return out
}

func has(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// search is the works that fit, in the order asked for, and how many there are.
func (c *catalogue) search(q plan, favourites, recent []string) ([]*entry, int) {
	ws := c.works
	if q.favouritesOnly {
		ws = keep(ws, func(w *entry) bool { return has(favourites, w.ID) })
	}
	if len(q.composers) > 0 {
		ws = keep(ws, func(w *entry) bool {
			for _, name := range q.composers {
				if n := folded(name); strings.Contains(folded(w.Composer), n) || strings.Contains(folded(w.ComposerShort), n) {
					return true
				}
			}
			return false
		})
	}
	if len(q.eras) > 0 {
		ws = keep(ws, func(w *entry) bool { return has(q.eras, w.era) })
	}
	for _, word := range q.titleWords {
		ws = keep(ws, func(w *entry) bool { return strings.Contains(folded(w.Title), folded(word)) })
	}
	if q.mode != "" {
		ws = keep(ws, func(w *entry) bool { return w.Stats != nil && strings.HasSuffix(w.Stats.Key, q.mode) })
	}
	if q.after != 0 { // composers alive after then, or of unknown dates (the model judges the year)
		ws = keep(ws, func(w *entry) bool {
			return (w.died == 0 || float64(w.died) > q.after) && (w.died != 0 || w.born == 0 || float64(w.born) >= q.after-80)
		})
	}
	if q.before != 0 {
		ws = keep(ws, func(w *entry) bool { return float64(w.born)+10 < q.before })
	}
	if q.minMinutes != 0 {
		ws = keep(ws, func(w *entry) bool { return w.Duration >= q.minMinutes*60 })
	}
	if q.maxMinutes != 0 {
		ws = keep(ws, func(w *entry) bool { return w.Duration > 0 && w.Duration <= q.maxMinutes*60 })
	}
	if !q.includeRecent {
		lately := recent[:min(Recent, len(recent))]
		if fresh := keep(ws, func(w *entry) bool { return !has(lately, w.ID) }); len(fresh) > 0 {
			ws = fresh
		}
	}
	total := len(ws)
	ws = append([]*entry(nil), ws...) // put in order below; the catalogue's own order is left alone

	fit := func(w *entry) float64 { // how near the mood asked for; higher is nearer
		fit, parts := 0.0, 0
		for _, m := range []struct {
			target *float64
			of     func(*entry) (float64, bool)
		}{{q.energy, c.energy}, {q.darkness, c.darkness}} {
			if m.target == nil {
				continue
			}
			v, measured := m.of(w)
			if !measured {
				return -9
			}
			fit -= (v - 1.5**m.target) * (v - 1.5**m.target)
			parts++
		}
		if parts == 0 {
			return 0
		}
		return fit
	}
	// each order: what to sort by (a work not measured gets the value that puts it last), and
	// whether the most comes first
	measured := func(k string, missing float64) func(*entry) float64 {
		return func(w *entry) float64 {
			if v := stat(w, k); v != nil {
				return *v
			}
			return missing
		}
	}
	or := func(v, missing float64) float64 {
		if v == 0 {
			return missing
		}
		return v
	}
	orders := map[string]struct {
		by   func(*entry) float64
		most bool
	}{
		"fastest": {measured("npm", 0), true}, "slowest": {measured("npm", 1e9), false},
		"loudest": {measured("vel", 0), true}, "quietest": {measured("vel", 999), false},
		"lowest": {measured("pitch", 999), false}, "highest": {measured("pitch", 0), true},
		"longest":  {func(w *entry) float64 { return w.Duration }, true},
		"shortest": {func(w *entry) float64 { return or(w.Duration, 1e9) }, false},
		"oldest":   {func(w *entry) float64 { return or(float64(w.born), 9999) }, false},
		"newest":   {func(w *entry) float64 { return float64(w.born) }, true},
	}
	order := q.order
	if order == "relevance" && q.after != 0 {
		order = "newest"
	}
	if o, known := orders[order]; known {
		sort.SliceStable(ws, func(i, j int) bool {
			if o.most {
				return o.by(ws[i]) > o.by(ws[j])
			}
			return o.by(ws[i]) < o.by(ws[j])
		})
	} else if q.energy != nil || q.darkness != nil {
		// a little chance, so that the same mood asked for twice is not the same list twice
		score := map[*entry]float64{}
		for _, w := range ws {
			score[w] = fit(w) + rand.Float64()*0.3
		}
		sort.SliceStable(ws, func(i, j int) bool { return score[ws[i]] > score[ws[j]] })
	} else {
		rand.Shuffle(len(ws), func(i, j int) { ws[i], ws[j] = ws[j], ws[i] })
	}
	return ws, total
}

func number(v *float64) string {
	if v == nil {
		return "?"
	}
	return strconv.FormatFloat(*v, 'f', -1, 64)
}

// workLine is a work as the model is shown it: its id, what it is, and what was measured of it.
func workLine(w *entry) string {
	title := w.Title
	if w.Movement != "" {
		title += " (" + w.Movement + ")"
	}
	bits := []string{w.ID, w.Composer, title}
	if w.born != 0 || w.died != 0 {
		born, died := "?", ""
		if w.born != 0 {
			born = strconv.Itoa(w.born)
		}
		if w.died != 0 {
			died = strconv.Itoa(w.died)
		}
		bits = append(bits, "composer "+born+"-"+died)
	}
	if w.Performer != "" {
		bits = append(bits, "roll played by "+w.Performer)
	}
	if w.Duration != 0 {
		bits = append(bits, fmt.Sprintf("%.0f min", w.Duration/60))
	}
	if s := w.Stats; s != nil {
		bits = append(bits, fmt.Sprintf("%s, %s npm, velocity %s, pitch %s-%s (median %s)", s.Key, number(s.NPM),
			number(s.Vel), number(s.Low), number(s.High), number(s.Pitch)))
	}
	return strings.Join(bits, " | ")
}

// Message is one turn of the conversation as the browser keeps it: who spoke ("user" or
// "assistant"), what was said, and the works the companion named with it.
type Message struct {
	Role string   `json:"role"`
	Text string   `json:"text"`
	IDs  []string `json:"ids"`
}

func (c *catalogue) conversation(messages []Message) string {
	var out []string
	for _, m := range messages[max(0, len(messages)-Turns):] {
		who := "Companion"
		if m.Role == "user" {
			who = "Listener"
		}
		text := []rune(m.Text)
		line := who + ": " + string(text[:min(1000, len(text))])
		var named []string
		for _, id := range m.IDs {
			if w, ok := c.byID[id]; ok && len(named) < ListMax {
				named = append(named, w.ID+" "+w.ComposerShort+": "+w.Title)
			}
		}
		if len(named) > 0 {
			line += "  [works mentioned: " + strings.Join(named, "; ") + "]"
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// Now is what is playing where the listener is listening.
type Now struct {
	Playing         bool
	Title, Composer string
}

// Pick is a work the companion named.
type Pick struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Movement *string  `json:"movement"`
	Composer string   `json:"composer"`
	Duration *float64 `json:"duration"`
	Year     *int     `json:"year,omitempty"` // when it was composed, as the model believes: only in a list
}

// Reply is the companion's answer: what it says, what to do ("none", "suggest", "play", "list")
// and the works that is about. Error is why the action was not carried out, when it was not.
type Reply struct {
	Reply  string `json:"reply"`
	Action string `json:"action"`
	Works  []Pick `json:"works"`
	Error  string `json:"error,omitempty"`
}

// Turn is one exchange. The last of messages is the listener's. heard is what they heard lately,
// newest first.
func Turn(lib Library, messages []Message, favourites []string, heard []history.Listen, now Now, zeus Zeus) (Reply, error) {
	if len(messages) == 0 || messages[len(messages)-1].Role != "user" || strings.TrimSpace(messages[len(messages)-1].Text) == "" {
		return Reply{}, ErrNothingSaid
	}
	cat := newCatalogue(lib)
	convo := cat.conversation(messages)
	recent := make([]string, 0, len(heard))
	for _, h := range heard {
		recent = append(recent, h.ID)
	}

	asked, err := zeus("Conversation so far:\n"+convo+"\n\nThe search for the listener's last message:", PlanSystem, PlanSchema)
	if err != nil {
		return Reply{}, err
	}
	said, _ := json.Marshal(asked)
	log.Printf("companion plan: %.400s", said)
	q := readPlan(asked)
	shown, searched, total := []*entry{}, false, 0
	if q.search {
		searched = true
		shown, total = cat.search(q, favourites, recent)
		limit := Shortlist
		if q.list || q.after != 0 {
			limit = ListMax
		}
		shown = shown[:min(limit, len(shown))]
	}
	allowed := map[string]bool{}
	for _, w := range shown {
		allowed[w.ID] = true
	}
	// works already in the conversation, so "yes, play that" can be answered
	for _, m := range messages[max(0, len(messages)-4):] {
		for _, id := range m.IDs {
			if w, ok := cat.byID[id]; ok && !allowed[id] {
				shown, allowed[id] = append(shown, w), true
			}
		}
	}

	var favs, lately []string
	for _, id := range favourites {
		if w, ok := cat.byID[id]; ok && len(favs) < 25 {
			favs = append(favs, w.ComposerShort+": "+w.Title)
		}
	}
	for _, h := range heard {
		if _, ok := cat.byID[h.ID]; ok && len(lately) < 12 {
			line := h.Composer + ": " + h.Title
			if !h.Finished {
				line += " (not finished)"
			}
			lately = append(lately, line)
		}
	}
	orElse := func(list []string, sep, none string) string {
		if len(list) == 0 {
			return none
		}
		return strings.Join(list, sep)
	}
	parts := []string{fmt.Sprintf("The library has %d works by %d composers.", len(cat.works), cat.composers)}
	if now.Playing && now.Title != "" {
		parts = append(parts, "Playing now: "+now.Composer+": "+now.Title+".")
	}
	parts = append(parts, "Favourites: "+orElse(favs, "; ", "none yet"),
		"Played lately (newest first): "+orElse(lately, "; ", "nothing yet"))
	if searched {
		parts = append(parts, fmt.Sprintf("The search for this request matched %d works; the ones to choose from:", total))
	} else {
		parts = append(parts, "Works to choose from:")
	}
	var lines []string
	for _, w := range shown {
		lines = append(lines, workLine(w))
	}
	parts = append(parts, orElse(lines, "\n", "(none)"), "\nConversation:\n"+convo+"\n\nYour answer to the listener's last message:")
	ans, err := zeus(strings.Join(parts, "\n"), ReplySystem, ReplySchema)
	if err != nil {
		return Reply{}, err
	}

	var ids []string
	given, _ := ans["ids"].([]any)
	for _, v := range given {
		if id, ok := v.(string); ok && allowed[id] {
			ids = append(ids, id)
		}
	}
	years, _ := ans["years"].([]any)
	action, _ := ans["action"].(string)
	if action != "suggest" && action != "play" && action != "list" {
		action = "none"
	}
	if (action == "play" || action == "suggest") && len(ids) == 0 {
		action = "none"
	}
	works := []Pick{}
	for i, id := range ids[:min(ListMax, len(ids))] {
		w := cat.byID[id]
		pick := Pick{ID: id, Title: w.Title, Composer: w.ComposerShort}
		if pick.Composer == "" {
			pick.Composer = w.Composer
		}
		if w.Movement != "" {
			pick.Movement = &w.Movement
		}
		if w.Duration != 0 {
			pick.Duration = &w.Duration
		}
		if action == "list" && i < len(years) {
			if y, ok := years[i].(float64); ok && y == math.Trunc(y) {
				year := int(y)
				pick.Year = &year
			}
		}
		works = append(works, pick)
	}
	reply, _ := ans["reply"].(string)
	if reply = strings.TrimSpace(reply); reply == "" {
		reply = "Sorry, I lost my thread there."
	}
	return Reply{Reply: reply, Action: action, Works: works}, nil
}
