# PianoPi design

A Raspberry Pi 4 permanently cabled to the Yamaha player piano (1980s, USB-MIDI DIN interface),
with an Adafruit PyBadge LC on its USB port as the control panel on the music desk. Modelled on
[hotpi](https://github.com/richmartin/hotpi) — read `hotpi/docs/PyBadge_Pi_Learnings.md` before
touching the badge or the image; this repo copies those patterns deliberately.

## Goals

1. **The piano plays with no server and no internet.** The Pi holds a full mirror of the MIDI
   library (~14 MB); browsing and playing never touch the network. murdoch adds extras — the web
   remote, library updates, smart-plug power — and losing it only removes those extras.
2. **Usable from the piano stool.** The badge browses the library, runs the transport, and is the
   whole interface for Performance mode. No phone needed.
3. **A loop station on an acoustic piano.** Performance mode records what is played on the keys
   and plays it back through the solenoids: record, loop, overdub, undo, save.
4. **The SD card survives.** Read-only root (overlayroot), data partition for everything that
   must persist, atomic writes, hardware watchdog. The Pi is NOT behind the piano's smart plug.

## The pieces

| Piece | Where | Job |
|---|---|---|
| `pianod/` | the Pi, systemd | Source of truth: the player, the looper, the library mirror, the queue |
| `badge/` | PyBadge LC | Shows what pianod pushes; sends it requests |
| `image/` | built on a laptop | The Pi's SD card, first boot ready |
| `regenerate_library.py` | murdoch | The librarian: builds the site + library.json from the gdrive source tree |

One protocol everywhere: newline-delimited JSON, requests with an `id`, replies echoing it, and
pushed `{"type": "state", ...}` once a second and on every change. The badge speaks it over the
usb_cdc data port; the `piano` CLI over a Unix socket; the web remote (later) will relay it from
murdoch over an outbound connection from the Pi.

## pianod

- **player.py** — plays an SMF to the piano. Pure `Cursor` over the event list; one worker
  thread; volume 1–11 as velocity scaling (11 = as written, 1 = silence), like the old browser
  player. Pause/stop send pedals-up + note-offs + All Notes Off (a "panic"), but only when
  something was actually sent (`MidiOut.dirty`), so idle transport fiddling stays silent.
- **looper.py** — Performance mode. `record()` → `close_loop()` (loop) or `finish_take()` (plays
  once); `toggle_overdub()` while playing commits a layer per pass of the loop, so undo peels
  overdubs back a pass at a time. Driven by `poll(now)` from the daemon's main loop every 5 ms;
  every method takes an explicit `now`, so the tests run without threads or sleeps.
- **library.py** — the mirror. `sync()` fetches library.json, validates it before replacing
  anything, then fetches whatever files are missing (they're immutable by id). Recordings live
  beside it and appear in the library as composer "Recordings".
- **midiio.py** — the only file that touches hardware. Port discovery by name substring
  (`PIANO_MIDI_OUT/IN`), and the **EchoGate**: if solenoid playback re-appears on the piano's
  MIDI OUT, recording during playback would capture every layer again, so the gate drops one
  incoming note-on per recently-sent note (window `PIANO_ECHO_MS`, 0 to disable).
- **daemon.py** — hotpi's heatd shape: `handle()` under one lock, `_serve_lines` per client,
  serial/socket server threads, systemd watchdog notify.

Configuration is environment variables, set in `pianod.service` if they ever need changing:
`PIANO_DATA`, `PIANO_SOCK`, `PIANO_SERIAL`, `PIANO_SERVER` (library source, default
http://piano.fam-mart.in, LAN only), `PIANO_MIDI_OUT`, `PIANO_MIDI_IN`, `PIANO_ECHO_MS`. Everything about
how this particular piano responds is in `calibration.json` instead (see the playback model).

## The panel (badge)

A programme for the piano, not a file browser. The redesign (2026-10-29, mockups at
https://claude.ai/artifact/RKDuDNzyUSPXWGkkHG3NaV) rests on four rules: the piano is the show
(an 88-key strip lights up with every key the sensors report, on Now Playing, in Performance and
as the calibration map); anything in six presses; say who's playing (a roll is a performance:
"Mozart, played by Wanda Landowska, Duo-Art roll"); one meaning per button.

**Buttons**, for enclosure labels: **A** = yes (play, choose, pause; *held*: star as a favourite;
in Performance: record → close loop → overdub), **B** = back (on Now Playing: stop; in
Performance: end take / stop / leave), **START** = Now Playing from anywhere and back (in
Performance: save the take), **SELECT** = Settings from anywhere and back, d-pad = move (lists:
left/right jump a section; Now Playing: volume and previous/next; Performance: undo/redo).

**Screens**: Play Something (Surprise me, Composers, Pianists, Collections, Favourites, Your
takes, Performance) → Composers by era, most works first → a composer (Play all, Shuffle, works
with lengths, rolls marked with the pianist) · Pianists → a pianist's rolls · Collections, by
rule (short pieces, nocturnes and slow pieces, dances and rags, showpieces and études, sonatas,
rolls, long listens) · Now Playing · Performance (the loop as lanes, one per layer, recording in
hammer-felt red) · Calibration (the keyboard as a map) · Settings (WiFi and its log, address,
library, calibrate, mic, piano, link).

**No flicker**: each screen's display tree is built once and its widgets only change what
differs (`ui.py`); `auto_refresh` is off and the display is refreshed by hand, so only changed
areas redraw. The first panel rebuilt the whole screen for every change.

**Type**: EB Garamond (titles), Barlow Condensed (details; 14 px, where the 8 stops reading as a
B) and Silkscreen (labels), as 1-bit PCF bitmap fonts made by `badge/tools/mkfonts.py` with the
same renderer as the mockups. Palette: ebony, ivory, brass, hammer-felt red.

**Live keys**: pianod batches every key the piano reports (playback and people alike) into
`{"type": "keys", "on": [...], "off": [...]}` pushes, at most twenty a second; a key pressed and
released within one batch still flashes. Long lists come from pianod in pages under the panel's
4 KB line limit. Layout maths and text fitting live in `layout.py`, pure Python, tested on the
laptop with the fonts' real widths (`badge/tests/font_widths.json`).

The panel is also the Pi's only screen, so it does the network (from hotpi): Settings → WiFi
shows the connection, joins a network (password on the keyboard, with a symbols set), and shows
NetworkManager's last log lines (the journal is in RAM but readable while the Pi is up). A join
that fails on a secured network is tried once more with PMF off. Raspberry Pi OS ships
NetworkManager's own WiFi switch off until a country is set; the image switches it on, and
pianod switches the radio on before any scan or join.

## The piano: Yamaha Disklavier "Wagon Grand", control wagon DKW10

Wagon settings pianod needs (both on the wagon's front panel):

- **MIDI** button lit (red). Off, the wagon ignores MIDI IN and the piano plays nothing.
- **MIDIOUT=KBD OUT**, toggled by the **R** (part cancel) button while in MIDI mode. The other
  setting, DELAY OUT, sends MIDI IN back out after the wagon's playback delay — it looks like an
  echo but carries none of the keys, so recording silently captures nothing.
- **MIDIIN=REALTIME**. The other setting, DELAY IN, holds incoming MIDI ~515 ms before playing it
  (it's what DELAY OUT keeps external synths in step with); realtime plays in ~66 ms.

The REC button is for floppies and does nothing in MIDI mode. The wagon-to-piano cable has worked
loose once: if MIDI is lit and the piano stays silent, reseat it.

## Hardware questions (answer at the piano before trusting the defaults)

Run a laptop with a 20-line mido probe against the real piano:

1. **Echo** — does solenoid playback appear on MIDI OUT? **Yes** (2026-10-29, KBD OUT): every
   note and its note-off, velocity as the sensors measured it (sent 70, reported 72–75).
   `PIANO_ECHO_MS=250`.
2. **Latency** — MIDI-in-to-hammer delay; send a note, time its echo. With MIDIIN=REALTIME
   **62–70 ms** for note-ons at velocity 70, 45–51 ms for note-offs (DELAY IN: 513–520 ms).
   Softer notes take longer — see below; it's per velocity and key in the calibration.
3. **Dynamics floor** — the minimum solenoid velocity. Middle C, realtime, sent velocity → what
   the key sensors reported → peak loudness on the laptop mic:

   | sent | 100 | 80 | 60 | 45 | 35 | 30 | 25 | 20 | 15 | ≤12 |
   |---|---|---|---|---|---|---|---|---|---|---|
   | sensor | 91 | 78 | 64 | 53 | 46 | 43 | 40 | 36 | 33 | 33 |
   | dBFS | −14.9 | −18.6 | −22.3 | −25.8 | −28.6 | −30.1 | −31.7 | −33.7 | −35.3 | −35.5 |

   **Floor: sent 15** (sensor 33); everything below plays the same. The range is compressed —
   sent 15–100 lands as 33–91 — so replaying a take with its recorded velocities comes out
   louder in quiet passages, every pass. Hence the velocity stage of the playback model.
   Your own playing (keys test): 30–86, sustain pedal reported on MIDI OUT.
4. **Boot time** — power-on to ready, for the smart-plug warm-up delay (server side, later).

## What goes wrong between a file and the strings (measured 2026-10-29)

Satie's Gnossienne No. 1 through pianod at volume 8, every note matched against the key sensors:
126 of 980 note-ons never sounded. Not a black-key problem (a sweep of all 88 keys at velocities
12–30, notes held 250 ms, sounded every one) but a **timing** one:

- **Short notes are cut off before the hammer lands.** A soft note takes ~145 ms from MIDI to
  strike (velocity 15; ~118 ms at 30, ~80 ms at 60). A note-off before then pulls the solenoid back
  and the note never sounds: held under 80 ms, 100% lost at velocity 15. The Gnossienne's grace
  notes are exactly this. Shortest hold that sounds, per key, single trial each:

  | velocity | min hold | strike |
  |---|---|---|
  | 15 | 100 ms (59 keys), 130 ms (28), 60 ms (1) | 124–184 ms |
  | 30 | 80 ms (73 keys), 60–100 ms (the rest) | 104–143 ms |
  | 60 | 40 ms (all 88; 20 ms never sounds) | 68–102 ms |

  Velocity dominates; the key barely matters. Min hold ≈ strike time − 40–50 ms (the hammer
  coasts once thrown).
- **Fast re-strikes of the same key** drop too: re-struck alone within 150 ms of its release, 51%.
- **The velocity map sank a quiet file onto the floor**: 74% of its notes went out at 15.
  The library comes from many sources (converted piano rolls, modern recordings), so its
  velocities don't mean any one thing — they need fitting per file, not one global map.
- **Soft notes land late.** Strike time spans ~70–185 ms with velocity, so uncompensated, the soft
  notes of a chord land up to ~75 ms after the loud ones.

## The playback model

Every note goes through two independent stages before it reaches the piano:

1. **What the music wants** — per file. Fit the file's own velocity spread onto the piano's usable
   range, then apply volume. Gives `iv`, the loudness wanted, in the piano's own sensor units.
   Performance takes skip the fit: they were recorded in those units.
2. **What this piano needs to produce it** — per key `k`, from the calibration:
   - **Velocity**: `ov = clamp(iv · sv(k) + mv(k), 1, 127)` — linear is a fair fit above the
     floor (a measured curve can replace it). Calibrated by loudness on the mic, not the sensors
     alone: a 40-year-old sensor can be off while its hammer is fine.
   - **Latency**: send the note-on `l_on(ov, k)` early so it strikes on time, and the note-off
     `l_off(k)` early (the dampers: ~45–50 ms). Under the pedal, strikes are weaker and so
     slower: `l_on_p(ov, k)`. The sustain pedal goes `l_cc_down` / `l_cc_up` early, measured from
     its own echo; other pedals an assumed 48 ms.
   - **Duration**: the hold actually sent is `id + l_on − l_off`, which already lengthens soft
     notes; then enforce `max(md(ov, k), …)` on it.
   - **Re-strike**: a key needs `mr(k)` after its note-off before it can sound again; if the next
     note-on comes sooner, shorten the previous note rather than lose the new one.
   - **Pedal**: with the sustain pedal down, soft notes strike much weaker, so a note that strikes
     under the pedal uses the key's pedal curve (`sv_p`, `mv_p`, floor `v_min_p`) when that asks
     for more than the plain one.

Because events now leave early by different amounts, the player looks ahead by the largest
latency (~200 ms) and sends in *send-time* order, not sound-time order. The calibration is one
file, `calibration.json` on the data partition; pianod loads it at start and after every
calibration. Without one, it falls back to the measured defaults above.

## Calibrate

A full calibration cycle run by the Pi itself — started from the badge (SELECT → Calibrate) or
`piano calibrate`, with an **optional delayed start** (default 10 minutes, counting down on the
badge, B cancels) so it can run with nobody home. Up to an hour; it's meant to be left alone.

- **Needs a microphone on the Pi** (the Pi 4's jack is output only: a USB mic, or a USB sound card
  with a mic in), fixed in one place under the lid, so calibrations are comparable over time. It
  uses the first capture device it finds, or `PIANO_MIC`, and records the mic's name in the
  calibration, so a change of mic isn't mistaken for every key drifting.
- **No mic, no Calibrate.** pianod takes half a second from the mic every 30 s and reports it in
  its state (`mic`: found and delivering sound, or why not); the badge greys the menu item out
  and says why, and pianod refuses `calibrate` without one.
- **Preflight**: a test note must come back from the key sensors (proves wagon MIDI on,
  MIDIOUT=KBD OUT, MIDIIN=REALTIME from the ~66 ms echo — DELAY IN shows as ~515 ms), and the
  mic must hear it above the room's noise floor. Fails with a message saying which setting.
  It runs **as soon as a calibration is asked for, before any countdown**, so a problem shows
  while whoever started it is still in the room — and again when the countdown ends.
- **Per key**, one note at a time, waiting for the damper and the room to go quiet between notes
  (the earlier laptop run failed exactly here: notes masked by the previous one ringing):
  velocity → mic loudness and sensor velocity (~8 points), `l_on` per velocity, `l_off`, `md`
  by searching the hold at a few velocities, `mr` by searching the re-strike gap.
- **Interruptions**: an unexpected key press (someone playing) or a loud room pauses it; it waits
  for quiet and carries on. Pianod refuses playback and Performance mode while calibrating;
  only cancel is accepted. Progress (key, stage, time left) is pushed like any other state.
- **First live run** (4 keys, laptop, 2026-10-29): ~21 s a key, so ~32 minutes for all 88.
  Strike 145 ms at velocity 12 down to 50 ms at 100; min hold 115–130 / 93 / 48 ms at 15 / 30
  / 60; re-strike gap only 40–45 ms. **Velocity saturates at 100**: 127 plays no louder, so the
  velocity fit ignores the flat top. On a laptop the first capture device may be an empty
  headset socket — `PIANO_MIC=default` there; preflight catches it.
- **Re-strikes are measured with the sustain pedal down, 3 tries out of 3.** The first full
  run (single tries, no pedal, 15 ms margin) gave F4 an mr of 38 ms, and the Gnossienne then
  lost 19 of 74 pedalled F4 re-strikes at exactly that gap. On F4 a 30 ms re-strike sounds 4/4
  without the pedal and 0/4 with it; 40 ms sounds 4/4 either way. Now F4 measures 77 ms
  (30 ms margin). That costs time: ~33 s a key, ~48 minutes for all 88 (~55 with the pedal curve).
- **With the pedal down, per key**: the curve again at 12 / 20 / 30 / 45 / 60, pedal held,
  sensor only (lifting the dampers is noisy). Near the floor a note sounds only sometimes, so from the bottom
  up each velocity is tried up to 3 times and counts only if every try sounds; above the first
  that does, one try each (~5 more minutes). These strikes also give the strike time under the
  pedal, and every one times the pedal itself, down and up, from its echo. Found because, after the second full calibration,
  the Gnossienne still lost 23 of 980 notes, all soft accompaniment. Notes fired together were
  the first suspect, but measured alone they cost 0–1 sensor units and never missed (192 notes in
  chords of 2–4). The pedal was it: in the Gnossienne, soft notes under the pedal missed 9%
  (without it, 1%). Measured on its own, C3 never sounds at 20–25 with the pedal down and
  only weakly at 30; the mic hears it 15–20 dB quieter (at 45 only ~3 dB); C4 at 20 is ~10 dB
  quieter. Other keys held down cost 2–3 sensor units. Why the pedal weakens the hammers isn't
  known: perhaps the pedal solenoid, held on, loads the supply they share.
  With the pedal curve the Gnossienne lost 4 of 980 (0.4%; was 23), all soft notes under the
  pedal on C3 / G#3 / C4; timing 10-90% within -13 to +38 ms. Soft notes under the pedal need
  +9 velocity (median over the keys), up to +24.
- **Results**: written atomically as a new `calibration.json`, the previous one kept, and a
  summary on the badge — including keys that changed noticeably since last time, which is how a
  failing solenoid or sensor gets noticed.

## What the observed notes showed, and the model that corrects itself (2026-11-28)

Rich: the mapping is per key and comes from the calibration; a velocity means what MIDI says it
means, the volume is a factor on it, and only then is it this piano's business; and pianod should
measure all the time and adjust as it plays ("if middle C at velocity 20 didn't sound, adjust
before the next one arrives"). This is what pianod is for.

**The front door** (`Calibration.standard`, `playable`): velocity x volume, laid straight onto
the loudness this piano can play, from its keys' calibration (about 39 to 88 in sensor units).
The per-piece fit is gone from the piano: it played the *p* opening of a Zeus-performed song at
the piano's ceiling (sent 71-127, sensors 71-93). The library's recordings, whose velocities are
of no particular scale, are put on MIDI's scale by the server (`music.Normalise`).

**110,890 observed notes** (1-28 November; `pianod/bin/observed-analysis.py`):

- 3.1% never sounded. 85% of those had been released before the hammer landed; the rest were held
  and silent, nearly all soft (sent under 30: 4-12% silent without the pedal).
- Strikes land late against the calibration: a median 9 ms, 4 ms for a loud note, 20 ms for a soft
  one, about twice that under the pedal (soft and pedalled: 43 ms), and about a millisecond more
  for every key already down. Each key has a lateness of its own, 3 to 16 ms, steady over weeks.
- No warm-up: the error is flat over a ten-minute session and much the same from day to day.
- The sensors stop at about 88 however hard a note is sent; sent above 100 plays no louder.
- Strikes read about 6 sensor units below what was asked. Not corrected: the calibration was
  made by the microphone, and the sensors measure the speed of the key, not the sound.

**The model corrects itself** (`adapt.py`, kept in `adapt.json` beside the calibration it was
learnt on; a new calibration starts it afresh, taught first from the log):

- *Lateness*: three small tables added to the calibration's send-to-strike time: by velocity band
  and pedal, by keys already down, by key. Each observed note moves them a little, an error
  counted as no more than 15 ms, the total bounded at 60 ms.
- *The floor*: a soft note held and silent raises that key's softest velocity by 3 at once (to at
  most 30); it eases back one step after 300 soft notes have sounded, more slowly if easing cost a
  note. A note that was not soft and still silent is not the floor's doing and changes nothing.
- *The hold*: the rendering never lets a note go before the model says it has struck.
- When the model has moved enough to matter, what is playing is rendered again from where it is
  (`Player.refresh`), without touching what is sounding.

Judged on notes it had never seen (learnt on 1-8 Nov, tested on 28,522 notes of 22-23 Nov;
`pianod/bin/observed-holdout.py`): within 10 ms of on time 52% -> 68%, within 20 ms 81% -> 90%;
with six or more keys down, within 20 ms 65% -> 95%; soft and pedalled, median 43 ms late ->
6 ms early. Of the 608 notes those days that were released too soon, 300 were let go before the
model's own predicted strike, which the hold rule now prevents; what the rest need is not known.

Not done: kernel-timed MIDI (the sequencer's queue and timestamps; needs a package the image
lacks), which would take Python's own jitter out of both the sending and the measuring.

## The library's home: piano.fam-mart.in (decided 2026-10-29)

- **LAN only**, never on the internet: a local DNS record on the UDM pointing at murdoch, and an
  Apache vhost restricted to LAN addresses, plain HTTP. murdoch-local owns the murdoch side
  (DNS, vhost, deploy); zeus noted not to copy the websocket ProxyPass block from the
  home.fam-mart.in vhost.
- Its own docroot, `/var/www/piano.fam-mart.in`, same layout as today (`/library.json` at the
  root, `/midi-files/<id>.mid`, the HTML). home.fam-mart.in stays frozen until retired.
- Published on murdoch by a script: pull this repo, run `regenerate_library.py` on the MIDI
  files (murdoch's gdrive mount) into the docroot. Today nothing regenerates the site: its
  library.json dates from 2025-12-06.
- The catalogue is tidied by `pianod/pianod/catalogue.py` (canonical composers with dates and
  eras, pianists and roll systems, clean titles, lengths), used by both the generator and
  pianod, so an old library.json still browses properly on the Pi.
- The web player (`web/`, published by the generator) only controls the Pi and piano: no sound in
  the browser, no remote control, no output selector. One page: library.json and people.json
  (portraits and a paragraph from Wikipedia, kept only if it's about a musician) for browsing;
  pianod's HTTP API for everything else (`pianod/pianod/web.py`, port 8080, library and
  playback commands only). murdoch passes `piano.fam-mart.in/api/` through to the Pi, so page
  and API share an origin; `/api/events` is server-sent events (state pushes and the keys as
  they move), which is also how the page knows whether the piano is connected. With
  `PIANO_WEB=<dir>` pianod serves the page itself, from its own mirror.
- Errors: pianod logs failed requests and the panel's tracebacks, and copies warnings and errors
  to murdoch's rsyslog (192.168.0.51:1514 → /var/log/pianopi/pianod.log; murdoch-local's).
- pianod syncs from `http://piano.fam-mart.in` (live 2026-10-29: 600 of 609 files kept their ids,
  matched by content; 9 new).

## Every playback observed (observe.py, 2026-11-01)

The key sensors echo every note the solenoids play, so ordinary playback is calibration data:
for each note-on sent, how long until the sensors saw it strike, how hard they say it landed, or
that it never sounded, with the pedal, how many notes were already sounding, how long it was
held if released before it struck, and what the calibration predicted. One JSON row per note in
`/var/lib/piano/observe/<day>.jsonl`, kept 60 days. `piano observed [DAYS]` summarises it: misses
and strike error by velocity, under the pedal, in chords, and the keys furthest from their
calibration.

Recording only; nothing feeds back. A full calibration stays the anchor (loudness needs the mic
and isolated notes, and the model only observes what it chooses to play, so music shows a key
getting worse far more readily than better). Paused during a calibration; a run of 20 notes with
no echo means nobody is listening (wagon off, MIDI not lit), and recording waits for an echo.
Once there is a week or two of it: how much does timing drift, over a piece and over days, and is
it worth slow, bounded updates toward what the music shows?

## Saxy's Band on the piano (live.py, 2026-10-30)

Saxy (saxy2.fam-mart.in, the jazz sax course) can play its Band's pianist on this piano, with
bass and drums from the tablet, and trade fours with a saxophone. The tablet sends; pianod plays.

- `GET /api/clock` → `{t}`: pianod's clock, wall seconds. The tablet takes the offset from the
  round trip with the smallest RTT and keeps its bar schedule in pianod's time.
- `POST /api/events` `{source, events: [{t, note, vel, dur} | {t, cc, value}], dryRun}` →
  `{accepted, late, now, horizon}`. `t` is when the note should *sound*; the playback model sends
  it early by its strike time (up to LEAD, 0.25 s), so anything with `t` ≥ `horizon` is on time.
  Saxy sends a bar ahead, two on WiFi. Late notes are dropped and counted, never played late; a
  late pedal change goes at once (a dropped pedal-up would leave the dampers off).
- `vel` is MIDI 1–127, capped at `PIANO_LIVE_CAP` (100) and mapped linearly onto sensor 33–91,
  then pianod's volume, then the calibration. A note held into the next batch is cut short in time
  for that batch to strike it again (mr).
- `POST /api/events/cancel` `{source}` silences that source now: pending notes dropped, its
  sounding notes off, its pedals up. The badge's Stop and Panic do the same for everyone.
- One player at a time: events are refused while the library plays (or in Performance mode or a
  calibration), and the library refuses to start while the Band has notes pending.
- `dryRun`: the same validation and accounting, nothing sent, curfew or not. Evening tests use it.
- `PIANO_CURFEW` (`HH:MM-HH:MM`, local, may cross midnight): inside it only dry runs are taken.
  It applies to this endpoint only; the badge and the library are someone at the piano.
- CORS for `PIANO_CORS` (`https://saxy2.fam-mart.in`), with Private Network Access on the
  preflight. The tablet's page is https, so it calls https://piano.fam-mart.in/api/ (murdoch's
  proxy), not the Pi's own http port.

## Later (server side, not in this repo yet)

- Recordings synced up into the library as performers, smart-plug power orchestration via the
  existing Mosquitto/zigbee2mqtt (plug on → warm-up wait → play; queue empty + no keys played +
  N minutes → panic, grace, plug off). Power metering is the "piano is actually on" signal.
- If someone is playing the keys (MIDI IN outside Performance mode), don't start remote playback
  and don't power off — `Pianod.last_input` already tracks this.


## The companion (companion.py, 2026-11-02)

"Ask the piano" in the web player: a conversation about what to play, which can see the library,
the favourites and the play history, and can play what it suggests.

- **All AI goes through Zeus** (the fleet's gateway, `POST $ZEUS_URL/ai/v1/chat`, a bearer token
  per app; Zeus picks the model). No model key anywhere near the Pi; the token is in
  `/var/lib/piano/zeus.env`, never in the browser or this repo.
- **Zeus's chat has no tool use**, so a turn is two calls with the searching in code between:
  the conversation becomes a search (composers, era, key, dates, length, an energy and a darkness
  to aim for, an order); pianod runs it over the catalogue and each work's measurements; the
  model then chooses from at most 12 (30 for a list) and answers `{reply, action, ids, years}`.
  Ids it wasn't shown are dropped, so it can't invent a work. "play" plays through pianod.
- **The measurements** (features.py) are made by the librarian into library.json: notes per
  minute, median velocity, register, pedal, chord density, a Krumhansl-Schmuckler key. "Dark" is
  minor, low and slow; "energy" is mostly notes per minute.
- **History** (history.py): each listen, how far it got and whether it finished, in
  `DATA/history.jsonl`, from the daemon's state once a second.
- The browser keeps the conversation (sessionStorage) and sends the last turns each time;
  pianod holds nothing between turns.


## Scores: sheet music the piano plays, and the page that follows it (2026-11-28)

Two shelves, kept apart on purpose: **recordings** (MIDI of someone's playing, the library above) and
**scores** (printed music, which becomes playable because Zeus can perform it).

- **pianod asks Zeus itself** (pipeline.py): `/ai/v1/omr` reads a PDF into MusicXML, `/ai/v1/perform`
  turns MusicXML into a performance. No other app is in the path (until 2026-11-28 the piano's scores
  went through Saxy, the saxophone course; Saxy's "Keep on the piano", `score_add`, still works and is
  Saxy's own feature). MusicXML that arrives as MusicXML is never "read". Parsing a score for its
  parts, unpacking `.mxl` and writing the MIDI file are ordinary code and live here.
- **What is kept per score** (`scores/<id>/`): the file it came from, `score.musicxml` (with Zeus's id
  on every note when Zeus supplied it), `perform.json` (Zeus's reply, whole), and `<id>.mid` beside
  the folder, written from the notes so the badge, the companion and the library treat a score as any
  other work.
- **The piano's settings for the piece in the player** (player.py `reshape`, state `transpose`,
  `speed`, `hands`, `playing_hands`): key (half steps; a note pushed off the keyboard comes back an
  octave), speed (0.25 to 2, the piece's own time is unchanged so a bar is always where it was), and
  which hands the piano plays (the staves of the performance; the other hand is the player's). They
  are forgotten when another piece is chosen. Key and speed work for recordings too.
- **The score page** (`#/score/<id>`, web/app.js): `score_sheet` returns the MusicXML and the
  performance's clock (`barsMs`, the printed bar of each performed bar, every note with its printed
  note id). Verovio (web/vendor, LGPL, no model) engraves it in the browser, in the key chosen; the
  page marks the bar the piano is in, lights the notes sounding (the piano's in red, the hand left to
  the player in blue and drawn lighter), turns the page, and a click in a bar goes there.
- **Tests**: pianod/tests (pipeline against a scripted Zeus, the store, the player, the daemon) and
  web-test/ (a real browser against a real pianod with a captured MIDI out: `cd web-test && npm test`).

## The bookshelf: a browsable catalogue over pluggable sources (shelf.py, sources.py, 2026-11-28)

- **A source is a plugin** (`sources.Source`): a name and a few words, `search(query)`, and, when it
  can list everything it has, `catalogue()`. `register()` adds one. Today: OpenScore Lieder (about
  1,460 songs, MusicXML, CC0), ASAP (235 solo piano works, MusicXML), Mutopia (about 460 piano pieces
  and songs, read from its PDFs) and IMSLP (search only: it lets people download, not programs).
  `exact` marks a source whose scores come as MusicXML, played as engraved rather than read from a page.
- **The shelves** (`shelf.Shelf`): every listing plugin's catalogue, gathered in the background about
  once a week into `scores/shelf.json`, so browsing never waits on the network and a source that is
  down keeps the list it gave last time. Each item is filed (`place`): the composer as the library
  spells them (Mutopia's "F. F. Chopin" is Chopin), a period (what the library knows, else the birth
  year, else the source's word), and a shelf within the composer (the source's set, else the kind of
  piece its title names).
- **Browsing** (`shelf` {path}): period > composer > shelf > works, e.g. Romantic > Franz Schubert >
  Lieder and songs. A composer with one shelf goes straight to the works. Each work says whether it is
  already on the piano (`have`, `have_state`). `score_import` takes one; `shelf_refresh` gathers again.
- **In the web player**: "Bookshelf" (`#/scores`): the periods, search across the sources, what is on
  the piano, and importing a file; `#/shelf/<period>/<composer>/<shelf>` are the shelves.
- **One name per composer** (`shelf_data.py`, `place`, `merge`): initials find their person by family
  name, first letter and birth year, among the library's composers, `shelf_data.PEOPLE`, or a full
  name another source gave ("S. Joplin" joins "Scott Joplin"); spellings that rule can't reach are
  listed (`SPELLINGS`). What the source said is kept (`composer_raw`), and a kept list is filed again
  on every start, so the names improve without asking the sources again.

## Correcting a misread bar: the bar editor, shared with Saxy (bars.py, 2026-11-28)

- **One implementation, Saxy's.** The bar grammar (`C4/q [E4 G4]/h r/q`, one line a staff), reading a
  bar into it and splicing a retyped bar back into the MusicXML are Saxy's `barpencil`: a Go package
  and CLI in the saxy repo (`backend/barpencil`), agreed with the Saxy agent 2026-11-28. pianod shells
  out to it (`bars.ask`): strict JSON on stdin, JSON on stdout, exit 1 with `{error:{code,message}}`
  for a refusal (`bad_bar`, `bad_ref`, `bar_unwritable`, `bad_score`). `image/build-barpencil.sh [arch]` builds it from the saxy2 repo at the commit in
  `.barpencil-version` into `pianod/bin/barpencil` (not in git); without it the page doesn't offer the
  editor. `pianod/tests/test_barpencil_real.py` holds the contract to the real program, and
  `web-test/beats.json` is Saxy's table of beats cases, which `web/bargrammar.js` passes too. The tests use stand-ins to the same contract (`pianod/tests/fake_barpencil.py`,
  `web-test/fake_barpencil.py`); the grammar's own tests are Saxy's.
- **What pianod keeps of a reading** (pipeline `_keep_reading`): `reading.json` (Zeus's omr job, each
  bar's box on its page, the reader's confidence and its reasons) and `pages/<n>.png` (Zeus keeps the
  page images only as long as the job's artefacts). `score.musicxml` is the reading as corrected so
  far, `score.asread.musicxml` what Zeus first read, `sheet.musicxml` Zeus's marked copy of what it
  last performed (the one the page draws: the notes' ids point into it).
- **Commands**: `score_bar {id, part, n}` (the staves as text, the meter, a one-bar score to engrave,
  `loses`, and `print`: page, box, confidence, flags), `score_bar_preview {…, staves}` (the bar as
  typed; nothing written), `score_bar_write {…, staves}` (written, noted in `edited`, and the score
  performed again; it stays playable meanwhile). `GET /api/score_page/<id>/<n>.png` is a page of the
  print. A bar whose rewrite would delete a second voice is refused until barpencil can keep voices.
- **On the page**: "Correct a bar" outlines the bars read with confidence under 0.6 and makes a click
  open the bar instead of playing from it: the bar as printed (the page image cropped by its box), as
  read, a field for each hand with the beats adding up as you type (`web/bargrammar.js`, a port of
  Saxy's barGrammar.ts), the editor's own words when a line doesn't add up, Apply and Cancel.
