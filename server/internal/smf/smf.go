// Package smf reads a Standard MIDI File into the timed events a device plays (package music).
//
// It keeps what a piano cares about and nothing more: the notes and the three pedals (sustain 64,
// sostenuto 66, soft 67), every channel folded together, at absolute seconds from the start. It
// reads files the way pianod's Python reader (smf.py, on the mido library) does, so a recording is
// the same piece on the server as it was on the Pi; the tests hold it to that on real files.
//
// Where the two differ it is on purpose: the Python refuses a file with a damaged track outright,
// and here whatever could be read of it is still played.
package smf

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sort"

	"piano/internal/music"
)

const defaultTempo = 500_000 // microseconds a beat: 120 bpm, what a file means when it says nothing

// item is one thing of a track that matters once the tracks are merged: a kept event, or a change
// of tempo, at a tick counted from the start of its track.
type item struct {
	tick  int64
	tempo int // microseconds a beat when this is a tempo change, else 0
	ev    music.Event
}

// Load reads a Standard MIDI File (format 0 or 1): the events in playing order, and how long the
// file runs in seconds.
//
// The duration is where the file ends, not where its last note does: like the Python, it counts
// every message's time, the closing end-of-track included, and nothing is trimmed from the tail.
// music.Duration(events) is the time of the last event when that is what is wanted.
//
// A file whose last track is cut short, or holds something unreadable, gives what was read up to
// there; a file with nothing to play is an error.
func Load(data []byte) (events []music.Event, duration float64, err error) {
	if len(data) < 4 || string(data[:4]) != "MThd" {
		return nil, 0, errors.New("not a MIDI file: it does not start with MThd")
	}
	if len(data) < 14 {
		return nil, 0, errors.New("MIDI file ends inside its header")
	}
	headLen := int64(binary.BigEndian.Uint32(data[4:8]))
	if headLen < 6 {
		return nil, 0, fmt.Errorf("MIDI header is %d bytes long, it must be at least 6", headLen)
	}
	format := int(binary.BigEndian.Uint16(data[8:10]))
	division := binary.BigEndian.Uint16(data[12:14])
	switch {
	case format == 2:
		// Its tracks are separate pieces with separate clocks; there is no one performance to make.
		return nil, 0, errors.New("MIDI format 2 (independent patterns) cannot be played as one piece")
	case format > 2:
		return nil, 0, fmt.Errorf("unknown MIDI format %d (only 0 and 1 are read)", format)
	case division&0x8000 != 0:
		return nil, 0, errors.New("MIDI file keeps SMPTE time (frames, not beats), which is not supported")
	case division == 0:
		return nil, 0, errors.New("MIDI file says it has 0 ticks to the beat, so its times mean nothing")
	}

	var items []item
	var endTick int64 // the latest tick any message of any track reaches
	var trouble error // why reading stopped early, if it did
	pos := 8 + headLen
	for track := 1; pos < int64(len(data)); {
		if int64(len(data))-pos < 8 {
			trouble = fmt.Errorf("the file ends inside a chunk header at byte %d", pos)
			break
		}
		name := string(data[pos : pos+4])
		size := int64(binary.BigEndian.Uint32(data[pos+4 : pos+8]))
		body := data[pos+8:]
		short := size > int64(len(body))
		if !short {
			body = body[:size]
		}
		pos += 8 + size
		if name != "MTrk" {
			continue // the format says to step over chunks one does not know
		}
		kept, last, terr := readTrack(body)
		items = append(items, kept...)
		endTick = max(endTick, last)
		if terr == nil && short {
			terr = errors.New("the file ends before the track does")
		}
		if terr != nil && trouble == nil {
			trouble = fmt.Errorf("track %d: %w", track, terr)
		}
		track++
	}

	// Merge: every track counts ticks from the same start, and one tempo map (wherever its changes
	// are written) governs them all. A stable sort keeps simultaneous messages in file order, so a
	// tempo change takes effect for what is written after it, as in the Python.
	sort.SliceStable(items, func(i, j int) bool { return items[i].tick < items[j].tick })
	ticksPerBeat := float64(division)
	tempo := defaultTempo
	var t float64
	var tick int64
	advance := func(to int64) {
		if to > tick {
			t += float64(to-tick) * float64(tempo) * 1e-6 / ticksPerBeat
			tick = to
		}
	}
	for _, it := range items {
		advance(it.tick)
		if it.tempo != 0 {
			tempo = it.tempo
			continue
		}
		it.ev.Time = t
		events = append(events, it.ev)
	}
	advance(endTick)

	if len(events) == 0 {
		if trouble != nil {
			return nil, 0, fmt.Errorf("nothing to play in this MIDI file: %w", trouble)
		}
		return nil, 0, errors.New("nothing to play in this MIDI file: it has no notes or pedalling")
	}
	music.Sort(events)
	return events, t, nil
}

// Duration is how long a MIDI file runs, in seconds: Load's duration without the events.
func Duration(data []byte) (float64, error) {
	_, d, err := Load(data)
	return d, err
}

// readTrack reads one track's messages: what is worth keeping, the tick of the last complete
// message, and why it stopped if that was not the end of the track. What was read before a fault
// is still returned.
func readTrack(b []byte) (kept []item, tick int64, err error) {
	var status byte // the running status: a channel message may leave its status byte out
	for i := 0; i < len(b); {
		at := i
		delta, n, ok := varint(b[i:])
		if !ok {
			return kept, tick, fmt.Errorf("a delta time at byte %d is cut short or too long", at)
		}
		i += n
		if i >= len(b) {
			return kept, tick, fmt.Errorf("the message at byte %d is cut short", at)
		}

		first := b[i]
		switch {
		case first == 0xff: // meta: type, length, data
			if i+1 >= len(b) {
				return kept, tick, fmt.Errorf("the meta event at byte %d is cut short", at)
			}
			kind := b[i+1]
			size, n, ok := varint(b[i+2:])
			end := i + 2 + n + size
			if !ok || end > len(b) {
				return kept, tick, fmt.Errorf("the meta event at byte %d is cut short", at)
			}
			tick += int64(delta)
			// A tempo is three bytes. One that is not, or that says zero, is junk like any other
			// meta event nobody needs (text, key and time signatures, whatever their contents):
			// the piece plays on at the tempo it had.
			if d := b[end-size : end]; kind == 0x51 && size >= 3 {
				if us := int(d[0])<<16 | int(d[1])<<8 | int(d[2]); us > 0 {
					kept = append(kept, item{tick: tick, tempo: us})
				}
			}
			i = end

		case first == 0xf0 || first == 0xf7: // system exclusive: length, data
			size, n, ok := varint(b[i+1:])
			end := i + 1 + n + size
			if !ok || end > len(b) {
				return kept, tick, fmt.Errorf("the system-exclusive message at byte %d is cut short", at)
			}
			tick += int64(delta)
			i = end

		default:
			if first >= 0x80 {
				i++
				if first < 0xf0 {
					status = first
				}
			} else if status == 0 {
				return kept, tick, fmt.Errorf("data at byte %d with no status byte before it", at)
			} else {
				first = status
			}
			need := dataBytes(first)
			if i+need > len(b) {
				return kept, tick, fmt.Errorf("the message at byte %d is cut short", at)
			}
			d := b[i : i+need]
			for _, v := range d {
				if v > 127 {
					return kept, tick, fmt.Errorf("the message at byte %d holds a data byte over 127", at)
				}
			}
			tick += int64(delta)
			i += need
			if ev, ok := keep(first, d); ok {
				kept = append(kept, item{tick: tick, ev: ev})
			}
		}
	}
	return kept, tick, nil
}

// keep is the event a channel message becomes, if the piano has a use for it.
func keep(status byte, d []byte) (music.Event, bool) {
	switch status & 0xf0 {
	case 0x90:
		if d[1] > 0 {
			return music.Event{Kind: music.On, A: int(d[0]), B: int(d[1])}, true
		}
		// A note-on with no velocity is a note-off: the format allows either spelling.
		return music.Event{Kind: music.Off, A: int(d[0])}, true
	case 0x80:
		return music.Event{Kind: music.Off, A: int(d[0])}, true
	case 0xb0:
		if d[0] == 64 || d[0] == 66 || d[0] == 67 {
			return music.Event{Kind: music.CC, A: int(d[0]), B: int(d[1])}, true
		}
	}
	return music.Event{}, false
}

// dataBytes is how many data bytes follow a status byte.
func dataBytes(status byte) int {
	switch status & 0xf0 {
	case 0xc0, 0xd0: // program change, channel pressure
		return 1
	case 0xf0:
		// System messages do not belong in a file, but a stray one should not cost the track.
		switch status {
		case 0xf1, 0xf3:
			return 1
		case 0xf2:
			return 2
		}
		return 0
	}
	return 2
}

// varint reads a MIDI variable-length number: its value and how many bytes it took. Four bytes is
// the most the format allows; longer, or cut off, is not a number.
func varint(b []byte) (value, n int, ok bool) {
	for n < len(b) && n < 4 {
		c := b[n]
		value = value<<7 | int(c&0x7f)
		n++
		if c < 0x80 {
			return value, n, true
		}
	}
	return 0, n, false
}
