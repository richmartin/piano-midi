package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sync"
)

// favourites keeps each person's starred pieces: one small file a person, under the data directory.
type favourites struct {
	dir string
	mu  sync.Mutex
}

var plainID = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,80}$`)

func (f *favourites) path(user string) (string, bool) {
	if !plainID.MatchString(user) {
		return "", false
	}
	return filepath.Join(f.dir, user+".json"), true
}

func (f *favourites) list(user string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.read(user)
}

func (f *favourites) read(user string) []string {
	ids := []string{}
	if p, ok := f.path(user); ok {
		if raw, err := os.ReadFile(p); err == nil {
			_ = json.Unmarshal(raw, &ids)
		}
	}
	return ids
}

// toggle stars a piece or takes the star off, and says which.
func (f *favourites) toggle(user, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.path(user)
	if !ok {
		return false, &httpError{status: 403, msg: "favourites need a signed-in person"}
	}
	ids, on := f.read(user), true
	for i, have := range ids {
		if have == id {
			ids, on = append(ids[:i], ids[i+1:]...), false
			break
		}
	}
	if on {
		ids = append(ids, id)
	}
	raw, _ := json.Marshal(ids)
	if err := os.MkdirAll(f.dir, 0o755); err != nil {
		return false, err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return false, err
	}
	return on, os.Rename(tmp, p)
}
