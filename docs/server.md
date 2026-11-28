# The piano server and its devices

Decided with Rich 2026-11-28. Before this, pianod on the Pi did everything (library, bookshelf,
scores, Zeus, the queue) and murdoch only served the static page. Now:

- **The server** (`server/`, Go on trellis, murdoch, piano.fam-mart.in, family SSO) owns everything
  that is not one particular instrument: the library of recordings, the bookshelf, the scores and
  their performances (Zeus), the bar editor, the queue of what is playing where, the web player.
- **A device** is somewhere music can be played. The server sends every device the same thing: a
  piece as timed events (`internal/music`), and a handful of transport commands. Devices today:
  - **the grand**, through **pianod** on the Pi. pianod is specific to this physical piano: it owns
    the tables that model it (calibration, latency, velocity, the keyboard's range, the curfew) and
    turns the server's events into the raw MIDI this piano needs, and the piano's keys back into
    events. It also drives the small panel beside the piano, which is a control surface onto the
    server for this piano. It holds no library, no scores, no queue.
  - **this browser's own sound** (a sampled piano in the page) and **any MIDI instrument plugged into
    the phone or laptop** (Web MIDI). The page itself is the device (`web/device.js`).
- **A target** is a device as the web player offers it: the grand first and by default, with whether
  it is ready or off; then this device's speakers; then each MIDI output the browser can see.

One queue and one transport implementation (the server's `session`), whatever the target.

## The device protocol

A device connects to the server; the server never connects to a device (the Pi is behind NAT, a
browser tab is a browser tab).

    GET  /api/device/stream?device=<id>&kind=<kind>&name=<name>     server-sent events: commands
    POST /api/device/report   {device, seq, state}                  the device's state, when it changes
                                                                     and at least every 5 s while playing
    GET  /api/pieces/<piece id>/events                               {id, duration, hands[], events[]}

Authentication: a browser device uses the signed-in user's session and belongs to that user alone;
pianod uses a bearer token (`PIANO_DEVICE_TOKEN`) and is the one device with id `grand`, shared by
the family. `kind` is `grand`, `speakers` or `midi`.

A device is **ready** while its stream is open. When it closes, the device is off; what was playing
there is over.

### Commands (each an SSE `data:` line of JSON, with `n` rising by one)

    {"n": 1, "cmd": "load", "piece": "<piece id>", "events": "/api/pieces/<id>/events",
     "title": "…", "composer": "…", "duration": 123.4,
     "at": 0, "transpose": 0, "speed": 1, "hands": [1, 2] | null, "play": true}
    {"n": 2, "cmd": "play"}            from where it is
    {"n": 3, "cmd": "pause"}           notes off, pedals up; the position is kept
    {"n": 4, "cmd": "seek", "t": 12.5}                 seconds, in the piece's own time
    {"n": 5, "cmd": "set", "transpose": -2, "speed": 0.8, "hands": [2], "volume": 80}    any of these
    {"n": 6, "cmd": "stop"}            notes off, pedals up, the piece forgotten
    {"n": 7, "cmd": "hello"}           sent first on every connection; the device answers with a report

- `load` replaces whatever was loaded. The device fetches `events` itself (with its own
  credentials) and, if `play`, starts at `at`.
- **Times are the piece's own**: `seek`, `at`, the reported `pos` and `duration` do not change with
  `speed`. A bar is always where it was.
- `transpose` is in half steps, −12…12. A note pushed off the instrument's keyboard comes back by
  an octave (for the grand and the sampled piano the keyboard is MIDI 21…108).
- `hands`: the staves to play, when the piece has hands (`hands[]` in its events reply); notes of
  other staves are skipped, events with no staff (the pedals) always play. `null`: everything.
- `speed` is 0.25…2. `volume` is 0…127 and is the device's own (the grand maps it to its volume;
  the sampled piano to its gain; a MIDI instrument gets it as channel volume, CC 7).
- A command the device cannot carry out is reported (`state.error`), never silently dropped.

### Events

    GET /api/pieces/<id>/events
    {"id": "…", "duration": 123.4, "hands": [1, 2],
     "events": [[0, "cc", 64, 127], [0, "on", 72, 96, 1], [0.5, "off", 72, 0, 1], …]}

`[time s, kind, a, b, staff?, figure?]`, in playing order (at one instant: release, pedal, then strike).
`on`: a = note, b = velocity 1…127. `off`: a = note. `cc`: a = 64 sustain, 66 sostenuto, 67 soft,
b = value. `staff` is present on a note that knows which hand it is. `figure`, when
present (with `staff`, 0 if unknown), numbers the notes of one ornament played out (a mordent's three
notes, a trill): an instrument may fit the figure to its own action as a whole.

### Reports

    POST /api/device/report
    {"device": "<id>", "seq": 12,
     "state": {"piece": "<piece id>" | null, "playing": true, "pos": 12.5, "duration": 123.4,
               "transpose": 0, "speed": 1, "hands": [1, 2] | null, "volume": 100,
               "ended": false, "error": null, "n": 5}}

- `n` is the last command carried out. `pos` is where the piece was when the report was made; the
  server (and the page) carry it forward from then while `playing`.
- `ended: true` once, when the loaded piece plays to its end; the server then moves the queue on.
- A device may add its own facts under `state.device` (the grand: `curfew`, `mode`, the build).
  The server passes them to the page untouched.
- Unknown fields in a report are refused (400), as everywhere.

## What the page sees

    GET  /api/targets                         the devices this user can play on: the grand (ready or off),
                                              and this user's own browser devices
    GET  /api/events?target=<device id>       server-sent events: {"type": "state", …} for that target
    POST /api/<command>   {"target": "<device id>", …}       play, toggle, pause, resume, stop, next, prev,
                                                              seek, volume, transpose, speed, hands

The state has the fields the page has always read (`id`, `title`, `composer`, `playing`, `pos`,
`duration`, `index`, `queue`, `transpose`, `speed`, `hands`, `playing_hands`, `sheet`, `volume`),
now per target, plus `target` and `ready`.

Commands that are not about a target (`scores`, `score_sheet`, `score_bar`, `shelf`, …) are the
same as they were on pianod; their fields are in the handlers and their tests.

## Where things stand (2026-11-28, evening)

- **The server** is deployed on murdoch (port 8630) and public behind family SSO at
  piano.fam-mart.in through the fleet's Cloudflare tunnel: library, bookshelf, scores, bar editor,
  the play hub, "Ask the piano" (`internal/companion`) and what was played (`internal/history`).
- **Tokens that are not people** (`narrow` in server.go): pianod's (`PIANO_DEVICE_TOKEN`: its
  stream, reports, pieces and `/api/panel/*`) and another app's for handing over a performance
  (`PIANO_HANDOFF_TOKEN`: `POST /api/score_add` only; Saxy's "Keep on the piano").
- **The panel** (`server/panel.go`, `POST /api/panel/<cmd>`): the badge's library and queue commands,
  answered as pianod used to answer them; pianod passes them on (`daemon._servers`). The piano's own
  favourites are the owner "grand"; a person's are their own.
- **pianod** connects as the grand (`device.py`) and forwards the panel. It still carries its old
  library, queue, scores, bookshelf and companion code, unused when it is the server's device; they
  are to be deleted once this has run on the real Pi and panel.
- **To do:** delete those from pianod; the piano's own keys echoed to the page; Saxy's live band
  through the server; stop regenerate_library.py publishing the old static player.
