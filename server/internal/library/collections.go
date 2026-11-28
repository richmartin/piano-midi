package library

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// A collection is a shelf of the home page made by a rule on each work: its title (as shown and
// as the source had it, lower case), its length, whether a named pianist plays it.
type collection struct {
	slug, name string
	has        func(w Work, text string) bool
}

func matching(pattern string) func(Work, string) bool {
	re := regexp.MustCompile(pattern)
	return func(_ Work, text string) bool { return re.MatchString(text) }
}

var collections = []collection{
	{"short", "Short pieces", func(w Work, _ string) bool { return w.Duration > 0 && w.Duration < 180 }},
	{"quiet", "Nocturnes and slow pieces", matching(`nocturne|berceuse|lullaby|r[eê]verie|consolation|romance|el[eé]gie|elegy|adagio|andante|` +
		`largo|lento|song|lied|barcarolle|pastoral|dream|tr[aä]umerei|clair de lune|serenade|` +
		`gymnop|gnossienne|meditation|intermezzo`)},
	{"dances", "Dances and rags", matching(`waltz|valse|mazurka|polonaise|polka|\brag\b|ragtime|tango|habanera|minuet|menuet|gavotte|` +
		`tarantell|bolero|danc|danse|march|jota|fandango|czardas|csardas|[eé]cossaise|l[aä]ndler|` +
		`two-step|cakewalk|galop|sarabande|bourr[eé]e|gigue|allemande|courante`)},
	{"showpieces", "Showpieces and études", matching(`[eé]tude|study|rhapsod|toccata|scherzo|campanella|fantasi|fantasy|paraphrase|` +
		`transcription|caprice|capriccio|variations|feux|fireworks|islamey|mephisto|presto`)},
	{"sonatas", "Sonatas", func(_ Work, text string) bool { return strings.Contains(text, "sonat") }},
	{"rolls", "Great pianists, on rolls", func(w Work, _ string) bool { return w.Performer != "" }},
	{"long", "Long listens", func(w Work, _ string) bool { return w.Duration >= 600 }},
}

// Shelf is a collection as the home page lists it.
type Shelf struct {
	Slug  string `json:"slug"`
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// Collection is the works on one shelf, by composer then title.
func (l *Library) Collection(slug string) ([]Work, error) {
	for _, c := range collections {
		if c.slug != slug {
			continue
		}
		l.mu.RLock()
		defer l.mu.RUnlock()
		var out []Work
		for _, w := range l.works {
			if c.has(w, strings.ToLower(w.Title+" "+w.Original)) {
				out = append(out, w)
			}
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].ComposerShort != out[j].ComposerShort {
				return out[i].ComposerShort < out[j].ComposerShort
			}
			if out[i].Title != out[j].Title {
				return out[i].Title < out[j].Title
			}
			return out[i].ID < out[j].ID
		})
		return out, nil
	}
	return nil, fmt.Errorf("no such collection %q", slug)
}

// Collections is the shelves that have something on them.
func (l *Library) Collections() []Shelf {
	out := []Shelf{}
	for _, c := range collections {
		if ws, _ := l.Collection(c.slug); len(ws) > 0 {
			out = append(out, Shelf{c.slug, c.name, len(ws)})
		}
	}
	return out
}

// All is every work's id, in order: what "play anything" shuffles.
func (l *Library) All() []string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	ids := make([]string, 0, len(l.works))
	for id := range l.works {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// People is how many composers and pianists the catalogue names.
func (l *Library) People() (composers, pianists int) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.composers, l.pianists
}
