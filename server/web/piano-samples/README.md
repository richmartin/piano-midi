# Piano samples

The sound of "this device's speakers" in the web player (`../device.js`, `SynthOutput`).

**Salamander Grand Piano** (a Yamaha C5), recorded by **Alexander Holm**, licensed
**Creative Commons Attribution 3.0 Unported (CC BY 3.0)** —
<https://creativecommons.org/licenses/by/3.0/>.

These thirty files are the mp3 conversion the Tone.js project hosts at
<https://tonejs.github.io/audio/salamander/>, downloaded unchanged on 2026-11-28: one note every
minor third from A0 to C8, at one loudness.

    A0  C1 Ds1 Fs1 A1  C2 Ds2 Fs2 A2  C3 Ds3 Fs3 A3  C4 Ds4 Fs4 A4
        C5 Ds5 Fs5 A5  C6 Ds6 Fs6 A6  C7 Ds7 Fs7 A7  C8

File names: the note's letter, `s` for a sharp, the octave (C4 is middle C, MIDI 60), `.mp3`.
So `Ds1.mp3` is D♯1 (MIDI 27) and `Fs4.mp3` is F♯4 (MIDI 66). `device.js` works the names out
from the MIDI numbers 21, 24, 27 … 108; a note in between is played from the nearest file, a
little faster or slower.

The licence asks for attribution wherever the samples are used: credit "Salamander Grand Piano by
Alexander Holm (CC BY 3.0)" somewhere a listener can find it.
