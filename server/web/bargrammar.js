// The bar grammar's arithmetic, for the line under each staff's field in the bar editor: what the
// typing adds up to so far. A port of Saxy's frontend/src/notation/barGrammar.ts (the grammar is
// Saxy's; its barpencil parses the pitches and rewrites the bar, and both pages are held to one
// table of cases). One staff per line: a note (C4, Db5, F#3), a rest (r), a chord ([C4 E4 G4]),
// each with a length (/w /h /q /e /s /t, one or two dots) or the previous token's, ~ for a tie, ( and ) where a slur begins and ends; s is a
// silent space; up to four voices on a staff are separated by |; a length ending in 3 (/e3) is a triplet's.

const LENGTHS = { w: 1, h: 1 / 2, q: 1 / 4, e: 1 / 8, s: 1 / 16, t: 1 / 32 };
// a note, a rest (r), a chord; or a silent space (s: time passes, nothing is printed), which cannot be tied
// (a length: its letter, then up to two dots, or a 3 for a triplet: two thirds of the plain length)
// a note or a chord may also end a slur and begin one: after the length, ~ then ) then ( , each optional
// and in that order (G4/q(  A4/e)  G4/e)(  G4/q~( ). A rest takes only the tie; a space takes neither.
const LEN = "(?:\\/([whqest])(\\.{1,2}|3)?)?", PITCH = "[a-g](?:##|bb|#|b|n)?[0-8]";
const TOKEN = new RegExp(`^(?:(?:${PITCH}|\\[(?:\\s*${PITCH})+\\s*\\])${LEN}~?\\)?\\(?|r${LEN}~?|s${LEN})$`, "i");
const GLYPHS = [[1 / 8, "⅛"], [1 / 4, "¼"], [1 / 3, "⅓"], [3 / 8, "⅜"], [1 / 2, "½"], [5 / 8, "⅝"], [2 / 3, "⅔"], [3 / 4, "¾"], [7 / 8, "⅞"]];

/** The tokens of one voice: whitespace splits, but a chord stays whole with its length and tie. */
export function tokensOf(text) {
  return text.match(/\[[^\]]*\](?:\/[^\s]*)?|\S+/g) ?? [];
}

/** The beats in a meter ("4/4" → 4, "6/8" → 6); undefined when the meter cannot be read. */
export function meterBeats(meter) {
  const m = /^\s*(\d+)\s*\/\s*(\d+)\s*$/.exec(meter);
  if (!m) return undefined;
  return Number(m[1]) > 0 && Number(m[2]) > 0 ? Number(m[1]) : undefined;
}

/** What one voice adds up to, in the meter's beats; undefined when a token is not the grammar's,
 *  the first token has no length, or the meter cannot be read. */
export function beatsOf(text, meter) {
  const m = /^\s*(\d+)\s*\/\s*(\d+)\s*$/.exec(meter);
  if (!m || !(Number(m[2]) > 0)) return undefined;
  let whole = 0, last;
  for (const tok of tokensOf(text)) {
    const t = TOKEN.exec(tok);
    if (!t) return undefined;
    const letter = t[1] || t[3] || t[5], mark = t[2] || t[4] || t[6] || "";
    let length = last;
    if (letter) {
      length = LENGTHS[letter.toLowerCase()];
      if (mark === "3") length *= 2 / 3; else if (mark === ".") length *= 1.5; else if (mark === "..") length *= 1.75;
    }
    if (length === undefined) return undefined;
    last = length;
    whole += length;
  }
  return whole * Number(m[2]);
}

/** A staff's line holds one to four voices separated by "|", each adding up on its own. The sum of
 *  each; undefined for one that cannot be added up, or that is empty beside others. */
export function voicesOf(text, meter) {
  const parts = text.split("|");
  return parts.map(v => (parts.length > 1 && !v.trim() ? undefined : beatsOf(v, meter)));
}

/** Beats as the page writes them: whole numbers plain, the common fractions as glyphs (3½), the rest to two places. */
export function beatsGlyph(n) {
  const whole = Math.floor(n + 1e-9), frac = n - whole;
  if (frac < 1e-6) return String(whole);
  const g = GLYPHS.find(([v]) => Math.abs(v - frac) < 1e-6);
  return g ? (whole ? String(whole) : "") + g[1] : String(Math.round(n * 100) / 100);
}

/** The line under a staff's field: the meter and the sum so far (of each voice, when there are
 *  several), or that a sum cannot be made yet. */
export function beatsLine(text, meter) {
  const voices = voicesOf(text, meter);
  const head = meterBeats(meter) === undefined ? "" : `${meter.trim()} · `;
  if (voices.some(b => b === undefined)) return `${head}can’t add this up yet`;
  if (voices.length > 1) return `${head}${voices.map(beatsGlyph).join(" + ")} beats so far, voice by voice`;
  return `${head}${beatsGlyph(voices[0])} ${Math.abs(voices[0] - 1) < 1e-9 ? "beat" : "beats"} so far`;
}
