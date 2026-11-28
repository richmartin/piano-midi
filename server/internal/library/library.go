// Package library is the catalogue of recordings: the MIDI files the librarian
// (regenerate_library.py) publishes into one directory, and the library.json that lists them by
// composer.
//
// The web page reads library.json itself, as it always has (JSONPath is the file to serve it).
// What the server needs of the catalogue is small: given the id of a work, what it is called, who
// wrote it, and which file to play.
package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

// Work is one recording of the library.
type Work struct {
	ID       string  // "file-id-000123"
	Title    string  // as the page shows it
	Composer string  // the composer's name in full, as the page shows it
	Duration float64 // seconds, as the librarian measured it; 0 if it has not
	Path     string  // its MIDI file: an absolute path inside the library's midi-files directory

	Movement      string // "II. Adagio", when the title was split
	ComposerShort string // "Chopin"
	Performer     string // the pianist's name, for a roll or a named recording
	Roll          string // the roll system ("Duo-Art"), when it is one
	Original      string // the title as the source had it

	ComposerSlug   string // "chopin": the composer's shelf
	PerformerShort string // "Bauer": the pianist as a narrow list names them
	Stats          *Stats // what the librarian measured of it (stats.go); nil if it has not
}

// Library is the catalogue of one directory, kept in memory.
type Library struct {
	dir string

	mu        sync.RWMutex
	works     map[string]Work
	composers int // how many the catalogue names, the unknown one aside
	pianists  int
	shelves   shelves // the same catalogue as lists to browse (browse.go)
	// The library.json the works were read from, to tell when it has been republished.
	modTime time.Time
	size    int64
	loaded  bool
}

// Open is the library published in dir (library.json and midi-files/ within it). It reads the
// catalogue if it can; a library whose catalogue is missing or bad is empty until a Reload
// succeeds, and Reload says what is wrong with it.
func Open(dir string) *Library {
	// Paths handed out are absolute whatever the server's working directory was when it started.
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	l := &Library{dir: dir}
	_ = l.Reload() // the caller's own Reload reports the error; an empty library is a valid start
	return l
}

// JSONPath is the catalogue file itself, which the web page is served as it is.
func (l *Library) JSONPath() string { return filepath.Join(l.dir, "library.json") }

// Count is how many works the catalogue lists.
func (l *Library) Count() int {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return len(l.works)
}

// A work's id is the name of its file, and the only thing a path is ever built from: nothing but
// this shape can leave the midi-files directory, whatever a request or a catalogue says.
var workID = regexp.MustCompile(`^file-id-[0-9]+$`)

// Work is the work with this id, if the catalogue lists it and its file is there to play.
func (l *Library) Work(id string) (Work, bool) {
	if !workID.MatchString(id) {
		return Work{}, false
	}
	l.mu.RLock()
	w, ok := l.works[id]
	l.mu.RUnlock()
	if !ok {
		return Work{}, false
	}
	// Looked at now, not when the catalogue was read: the librarian writes files and catalogue
	// separately. Lstat, so that a link planted among the files leads nowhere.
	info, err := os.Lstat(w.Path)
	if err != nil || !info.Mode().IsRegular() {
		return Work{}, false
	}
	return w, true
}

// catalogue is as much of library.json (version 2) as is read here.
type catalogue struct {
	Version   int `json:"version"`
	Composers []struct {
		Name  string `json:"name"`
		Short string `json:"short"`
		Slug  string `json:"slug"`
		First string `json:"first"`
		Sort  string `json:"sort"`
		Born  *int   `json:"born"`
		Died  *int   `json:"died"`
		Era   string `json:"era"`
		Works []struct {
			ID        string          `json:"id"`
			Title     string          `json:"title"`
			Duration  *float64        `json:"duration"`
			Movement  string          `json:"movement"`
			Performer string          `json:"performer"`
			Roll      string          `json:"roll"`
			Original  string          `json:"original"`
			Stats     json.RawMessage `json:"stats"`
		} `json:"works"`
	} `json:"composers"`
	Pianists []struct {
		Name  string   `json:"name"`
		Slug  string   `json:"slug"`
		Short string   `json:"short"`
		Born  *int     `json:"born"`
		Died  *int     `json:"died"`
		Works []string `json:"works"`
	} `json:"pianists"`
}

// Reload reads library.json again if it has changed since it was last read (by its modification
// time and size, so that asking often costs one stat). A catalogue that cannot be read or is not
// what it should be is an error, and the one in memory stays as it was.
func (l *Library) Reload() error {
	// One reload at a time; lookups go on against the old catalogue until the new one is ready.
	l.mu.Lock()
	defer l.mu.Unlock()

	path := l.JSONPath()
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("the library's catalogue cannot be read: %w", err)
	}
	if l.loaded && info.ModTime().Equal(l.modTime) && info.Size() == l.size {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("the library's catalogue cannot be read: %w", err)
	}
	works, lists, composers, pianists, err := parse(raw, filepath.Join(l.dir, "midi-files"))
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	l.works, l.modTime, l.size, l.loaded = works, info.ModTime(), info.Size(), true
	l.composers, l.pianists, l.shelves = composers, pianists, lists
	return nil
}

// parse turns a library.json into its works by id, their files in midiDir, and the lists to browse.
func parse(raw []byte, midiDir string) (map[string]Work, shelves, int, int, error) {
	var c catalogue
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, shelves{}, 0, 0, fmt.Errorf("not the JSON a catalogue should be: %w", err)
	}
	if c.Version != 2 {
		return nil, shelves{}, 0, 0, fmt.Errorf("catalogue version %d, where only version 2 is understood", c.Version)
	}
	if c.Composers == nil {
		return nil, shelves{}, 0, 0, errors.New("the catalogue has no composers list")
	}
	names, shorts := map[string]string{}, map[string]string{}
	for _, p := range c.Pianists {
		names[p.Slug], shorts[p.Slug] = p.Name, p.Short
	}
	works, composers := map[string]Work{}, 0
	for i, comp := range c.Composers {
		if comp.Slug != "unknown" && len(comp.Works) > 0 {
			composers++
		}
		if comp.Name == "" {
			return nil, shelves{}, 0, 0, fmt.Errorf("composer %d of the catalogue has no name", i+1)
		}
		for j, w := range comp.Works {
			if w.ID == "" || w.Title == "" {
				return nil, shelves{}, 0, 0, fmt.Errorf("work %d of %s has no id or no title", j+1, comp.Name)
			}
			if !workID.MatchString(w.ID) {
				continue // not a recording of this library; it has no file here and cannot be asked for
			}
			work := Work{ID: w.ID, Title: w.Title, Composer: comp.Name,
				Path: filepath.Join(midiDir, w.ID+".mid"), Movement: w.Movement, ComposerShort: comp.Short,
				Performer: names[w.Performer], Roll: w.Roll, Original: w.Original,
				ComposerSlug: comp.Slug, PerformerShort: shorts[w.Performer]}
			work.Stats = readStats(w.Stats)
			if work.ComposerShort == "" {
				work.ComposerShort = comp.Name
			}
			if w.Duration != nil {
				work.Duration = *w.Duration
			}
			works[w.ID] = work
		}
	}
	return works, shelve(c, works), composers, len(c.Pianists), nil
}
