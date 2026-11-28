package library

import (
	"fmt"
	"sort"
)

// The catalogue as lists to browse: what the panel beside the piano pages through (composers, a
// composer's works, pianists, a pianist's rolls). The web page reads library.json itself; the panel
// has 192 KB of memory and asks for a list at a time.

// Composer is a composer as a list shows them. Born, Died and Era are null where the catalogue
// does not know (the unknown composer, and a few whose dates nobody has).
type Composer struct {
	Name  string  `json:"name"`
	Slug  string  `json:"slug"`
	Short string  `json:"short"`
	First string  `json:"first"`
	Sort  string  `json:"sort"` // the librarian's key for the order the catalogue is in
	Born  *int    `json:"born"`
	Died  *int    `json:"died"`
	Era   *string `json:"era"`   // "baroque", "classical", "romantic", "modern"
	Works int     `json:"works"` // how many recordings of theirs the library has
}

// Pianist is someone whose playing the library has, on rolls or named recordings.
type Pianist struct {
	Name  string `json:"name"`
	Slug  string `json:"slug"`
	Short string `json:"short"`
	Born  *int   `json:"born"`
	Died  *int   `json:"died"`
	Works int    `json:"works"`
}

// shelves is the catalogue's lists, each with the ids of its works in the catalogue's own order
// (the librarian has already put composers in theirs and a work's movements together).
type shelves struct {
	composers []shelf[Composer]
	pianists  []shelf[Pianist]
}

type shelf[T any] struct {
	who T
	ids []string
}

// shelve makes the lists of a catalogue whose works have been read. Only those works count: an
// entry that is no recording of this library cannot be played, so no list offers it.
func shelve(c catalogue, works map[string]Work) shelves {
	var out shelves
	for _, comp := range c.Composers {
		who := Composer{Name: comp.Name, Slug: comp.Slug, Short: comp.Short, First: comp.First, Sort: comp.Sort,
			Born: comp.Born, Died: comp.Died}
		if who.Short == "" {
			who.Short = comp.Name
		}
		if comp.Era != "" {
			era := comp.Era
			who.Era = &era
		}
		ids := []string{}
		for _, w := range comp.Works {
			if _, listed := works[w.ID]; listed {
				ids = append(ids, w.ID)
			}
		}
		who.Works = len(ids)
		out.composers = append(out.composers, shelf[Composer]{who, ids})
	}
	for _, p := range c.Pianists {
		ids := []string{}
		for _, id := range p.Works {
			if _, listed := works[id]; listed {
				ids = append(ids, id)
			}
		}
		out.pianists = append(out.pianists, shelf[Pianist]{
			Pianist{Name: p.Name, Slug: p.Slug, Short: p.Short, Born: p.Born, Died: p.Died, Works: len(ids)}, ids})
	}
	// Whoever has most to hear comes first; among equals, the catalogue's order stands.
	sort.SliceStable(out.pianists, func(i, j int) bool { return out.pianists[i].who.Works > out.pianists[j].who.Works })
	return out
}

// Composers is every composer the catalogue names, in its order (by family name, the unknown
// composer last).
func (l *Library) Composers() []Composer {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]Composer, 0, len(l.shelves.composers))
	for _, s := range l.shelves.composers {
		out = append(out, s.who)
	}
	return out
}

// Pianists is every pianist, whoever has most in the library first.
func (l *Library) Pianists() []Pianist {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]Pianist, 0, len(l.shelves.pianists))
	for _, s := range l.shelves.pianists {
		out = append(out, s.who)
	}
	return out
}

// the works with these ids, in that order (called with the lock held).
func (l *Library) listed(ids []string) []Work {
	out := make([]Work, 0, len(ids))
	for _, id := range ids {
		out = append(out, l.works[id])
	}
	return out
}

// WorksOf is a composer's works, in the catalogue's order.
func (l *Library) WorksOf(slug string) ([]Work, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	for _, s := range l.shelves.composers {
		if s.who.Slug == slug {
			return l.listed(s.ids), nil
		}
	}
	return nil, fmt.Errorf("no such composer %q", slug)
}

// PianistWorks is what the library has of a pianist's playing.
func (l *Library) PianistWorks(slug string) ([]Work, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	for _, s := range l.shelves.pianists {
		if s.who.Slug == slug {
			return l.listed(s.ids), nil
		}
	}
	return nil, fmt.Errorf("no such pianist %q", slug)
}

// Works is the whole library by composer (the name in full) and then title: the order "play
// everything" goes in when it is not shuffled.
func (l *Library) Works() []Work {
	l.mu.RLock()
	defer l.mu.RUnlock()
	out := make([]Work, 0, len(l.works))
	for _, w := range l.works {
		out = append(out, w)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Composer != b.Composer {
			return a.Composer < b.Composer
		}
		if a.Title != b.Title {
			return a.Title < b.Title
		}
		return a.ID < b.ID
	})
	return out
}
