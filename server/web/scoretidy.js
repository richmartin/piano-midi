// Before a score is drawn: hairpins that make no sense are left out.
//
// A hairpin in MusicXML is two marks, where it opens and where it stops. A reading from a printed
// page can lose one of the pair, or give a piano part the hairpins of the line above it, and then
// an opening has no stop (the engraver draws it on and on across the systems, one on top of the
// next) or a stop has nothing to stop. The notes are not touched and neither is the stored score:
// this only decides what is drawn. A hairpin is kept when its opening is followed by its stop
// before another opens on the same staff of the same part.

const DIRECTION = /<direction\b[^>]*>[\s\S]*?<\/direction>/g;

/** The score with unpaired hairpins taken out; `dropped` says how many marks went. */
export function tidyHairpins(xml) {
  let dropped = 0;
  const out = xml.replace(/<part\b[^>]*>[\s\S]*?<\/part>/g, part => {
    const open = new Map();                  // "staff/number" -> index of the opening still waiting for its stop
    const marks = [];                        // every direction holding a wedge: {at, end, keep}
    for (const m of part.matchAll(DIRECTION)) {
      const w = /<wedge\b([^>]*?)\/?>/.exec(m[0]);
      if (!w) continue;
      const type = (/type="(\w+)"/.exec(w[1]) || [])[1];
      const key = ((/<staff>(\d+)<\/staff>/.exec(m[0]) || [])[1] || "1") + "/" + ((/number="(\d+)"/.exec(w[1]) || [])[1] || "1");
      const mark = { at: m.index, end: m.index + m[0].length, keep: true };
      marks.push(mark);
      if (type === "stop") {
        if (open.has(key)) open.delete(key);
        else mark.keep = false;              // a stop with nothing open
      } else if (type === "crescendo" || type === "diminuendo") {
        if (open.has(key)) open.get(key).keep = false;       // the one before never stopped
        open.set(key, mark);
      }
    }
    for (const mark of open.values()) mark.keep = false;     // still open when the part ends
    let made = "", from = 0;
    for (const mark of marks) {
      if (mark.keep) continue;
      made += part.slice(from, mark.at);
      from = mark.end;
      dropped++;
    }
    return made + part.slice(from);
  });
  return { xml: out, dropped };
}

/** Where the piano's hands are printed. The performance numbers a hand within the piano part
 *  (1 the upper staff, 2 the lower); the engraver numbers the staves of the whole page from the
 *  top. With a voice or a violin printed above the piano, the right hand is the page's second
 *  staff, not its first. Returns what to add to a hand to get its staff on the page. */
export function staffBefore(parts, pianoParts) {
  let before = 0;
  for (const p of parts || []) {
    if ((pianoParts || []).includes(p.id)) return before;
    before += p.staves || 1;
  }
  return 0;
}

/** The score without clefs, key signatures and time signatures that only say again what is already
 *  so. A page read one system at a time can restate them at the start of each system; the engraver
 *  takes each for a change and announces it at the end of the line before (a clef before the bar
 *  line, a key signature after it). A real change differs from what was in force and is kept.
 *  Only what is drawn is decided here; `dropped` says how many marks went. */
export function tidyRestated(xml) {
  let dropped = 0;
  const out = xml.replace(/<part\b[^>]*>[\s\S]*?<\/part>/g, part => {
    const now = new Map();                   // "clef/1", "key/", "time/" -> what is in force, spaces removed
    return part.replace(/<attributes\b[^>]*>[\s\S]*?<\/attributes>/g, attrs => {
      const made = attrs.replace(/\s*<(clef|key|time)\b([^>]*)>[\s\S]*?<\/\1>/g, (el, kind, tag) => {
        const which = kind + "/" + ((/number="(\d+)"/.exec(tag) || [])[1] || (kind === "clef" ? "1" : ""));
        const says = el.replace(/\s+/g, "");
        if (now.get(which) === says) { dropped++; return ""; }
        now.set(which, says);
        return el;
      });
      return /<attributes\b[^>]*>\s*<\/attributes>/.test(made) ? "" : made;
    });
  });
  return { xml: out, dropped };
}
