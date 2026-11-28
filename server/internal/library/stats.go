package library

import "encoding/json"

// Stats is what the librarian measured of a recording (features.py, written into library.json as
// the work's "stats"): what the companion goes by when asked for the fastest piece, or a dark one.
// A measurement the catalogue does not give is nil.
type Stats struct {
	NPM    *float64 // notes a minute
	Notes  *float64 // how many notes
	Vel    *float64 // the median velocity, 1…127
	Pitch  *float64 // the median pitch, as a MIDI note
	Low    *float64 // the lowest note
	High   *float64 // the highest
	Pedal  *float64 // the share of the time the sustain pedal is down, 0…1
	Poly   *float64 // notes struck together, on average
	Key    string   // "E minor", "Db major"
	Keyfit *float64 // how well the notes fit that key, 0…1
}

// readStats reads a work's "stats". It takes what it understands and never fails: measurements
// are extra, and a catalogue must not be refused (and the piano left with no library) because one
// of them is of a shape nobody expected. Nothing measured, or no object at all, is nil.
func readStats(raw json.RawMessage) *Stats {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || len(m) == 0 {
		return nil
	}
	num := func(k string) *float64 {
		if v, ok := m[k].(float64); ok {
			return &v
		}
		return nil
	}
	s := &Stats{NPM: num("npm"), Notes: num("notes"), Vel: num("vel"), Pitch: num("pitch"), Low: num("low"),
		High: num("high"), Pedal: num("pedal"), Poly: num("poly"), Keyfit: num("keyfit")}
	s.Key, _ = m["key"].(string)
	return s
}
