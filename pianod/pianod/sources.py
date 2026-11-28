"""Online sheet-music sources the bookshelf browses and searches: public domain and open licences
only. Each is a plugin (class Source, at the foot of this file); shelf.py makes one browsable
catalogue of whatever the plugins can list.

  asap      ASAP: some 230 solo piano works (Bach to Prokofiev) as MusicXML, on GitHub.

  openscore OpenScore Lieder: ~1,300 songs for voice and piano as MusicXML (.mxl), CC0, on GitHub.
            MusicXML needs no reading from a page: the piano plays the accompaniment as engraved.
            Searched in a list of its files, fetched from GitHub once a day.
  mutopia   The Mutopia Project: engraved public-domain and CC scores, each with its LilyPond source,
            a PDF and a plain (mechanical) MIDI, all downloadable directly. Fully automatic.
  imslp     IMSLP: most of the classical piano repertoire as PDF scans. Searched here, but its file
            downloads sit behind a bot check (a CAPTCHA), which pianod doesn't get round: a result
            links to the IMSLP page, Rich downloads the PDF himself, and imports it (scores.py).

Every search returns items of one shape:

  {"source", "ref" (the source's own id), "title", "composer", "detail" (opus, year, edition),
   "licence", "formats": {"mid"|"pdf"|"ly"|"xml": url}, "page": url to open in a browser,
   "auto": True if pianod can fetch it by itself}

A source that's down or changes its pages returns [] with a warning: the browser shows what the
others found.
"""

from __future__ import annotations

import html
import json
import logging
import re
import time
import unicodedata
import urllib.parse
import urllib.request

LOG = logging.getLogger("pianod")
UA = "pianod-score-browser/1 (a household piano; private use)"
TIMEOUT = 20


def safe_url(url: str) -> str:
    """Percent-encode what isn't ASCII (OpenScore's paths have umlauts: "Ständchen"), leaving what's
    already encoded alone."""
    return urllib.parse.quote(url, safe=":/?&=%#,+;@!$'()*[]~")


def _get(url: str) -> bytes:
    req = urllib.request.Request(safe_url(url), headers={"User-Agent": UA})
    with urllib.request.urlopen(req, timeout=TIMEOUT) as r:
        return r.read()


def _text(fragment: str) -> str:
    return " ".join(html.unescape(re.sub(r"<[^>]+>", " ", fragment)).split())


# --- OpenScore Lieder ----------------------------------------------------------------------
OPENSCORE_TREE = "https://api.github.com/repos/OpenScore/Lieder/git/trees/main?recursive=1"
OPENSCORE_RAW = "https://raw.githubusercontent.com/OpenScore/Lieder/main/"
OPENSCORE_PAGE = "https://github.com/OpenScore/Lieder/tree/main/"
TREE_TTL = 24 * 3600
_tree = {"at": 0.0, "songs": []}


def _fold(s: str) -> str:
    return "".join(c for c in unicodedata.normalize("NFD", s) if not unicodedata.combining(c)).lower()


def openscore_songs(tree: dict) -> list[dict]:
    """scores/<Family,_First>/<Set or _>/<Song>/lc123.mxl -> one song each."""
    out = []
    for t in tree.get("tree", []):
        m = re.fullmatch(r"scores/([^/]+)/([^/]+)/([^/]+)/(lc\d+)\.mxl", t.get("path", ""))
        if not m:
            continue
        comp, coll, song, lc = (urllib.parse.unquote(x).replace("_", " ").strip() for x in m.groups())
        if "," in comp:
            fam, first = (x.strip() for x in comp.split(",", 1))
            comp = f"{first} {fam}"
        out.append({"source": "openscore", "ref": lc, "title": song, "composer": comp,
                    "composer_dates": None, "detail": "" if coll in ("", "_") else coll,
                    "instrument": "Voice and piano", "licence": "CC0 (public domain)",
                    "formats": {"mxl": OPENSCORE_RAW + t["path"]},
                    "page": OPENSCORE_PAGE + t["path"].rsplit("/", 1)[0], "auto": True,
                    "_text": _fold(f"{comp} {coll} {song}")})
    return out


OPENSCORE_COMPOSERS = "https://raw.githubusercontent.com/OpenScore/Lieder/main/data/composers.yaml"


def openscore_dates(yaml: str) -> dict[str, str]:
    """data/composers.yaml (flat blocks of "  key: value") -> folded composer name -> "1797–1828"."""
    out, cur = {}, {}

    def keep():
        if cur.get("name") and cur.get("born"):
            out[_fold(cur["name"])] = f"{cur['born']}–{cur.get('died', '')}".rstrip("–") if cur.get("died") else f"b. {cur['born']}"
    for line in yaml.splitlines():
        if line and not line[0].isspace() and line.rstrip().endswith(":"):
            keep()
            cur = {}
        m = re.match(r"\s+(name|born|died):\s*(.+?)\s*$", line)
        if m:
            cur[m[1]] = m[2].strip("'\"")
    keep()
    return out


def openscore(query: str, get=_get, now=time.time) -> list[dict]:
    if not _tree["songs"] or now() - _tree["at"] > TREE_TTL:
        _tree["songs"] = openscore_songs(json.loads(get(OPENSCORE_TREE)))
        _tree["at"] = now()
    words = _fold(query).split()
    hits = [s for s in _tree["songs"] if all(w in s["_text"] for w in words)]
    return [{k: v for k, v in s.items() if k != "_text"} for s in hits[:40]]


# --- Mutopia ------------------------------------------------------------------------------
MUTOPIA = "https://www.mutopiaproject.org/cgibin/make-table.cgi"


def parse_mutopia(page: str) -> list[dict]:
    out = []
    for table in re.findall(r'<table class="table-bordered result-table">(.*?)</table>', page, re.S):
        cells = [c for c in re.findall(r"<td[^>]*>(.*?)</td>", table, re.S)]
        text = [_text(c) for c in cells]
        if len(text) < 9:
            continue
        links = dict((ext, url) for url, ext in
                     re.findall(r'href="(https://www\.mutopiaproject\.org/ftp/[^"]+?\.(ly|mid|pdf|zip))"', table))
        a4 = re.search(r'href="(https://www\.mutopiaproject\.org/ftp/[^"]+-a4\.pdf)"', table)
        if a4:
            links["pdf"] = a4.group(1)
        info = re.search(r'piece-info\.cgi\?id=(\d+)', table)
        composer = re.sub(r"^by\s+", "", text[1])
        dates = re.search(r"\(([^)]*)\)\s*$", composer)
        out.append({
            "source": "mutopia", "ref": info.group(1) if info else links.get("ly", ""),
            # the opus is a column of its own: "Nocturne" alone is one of twenty
            "title": f"{text[0]}, {text[2]}" if text[2] and text[2] != "\xa0" and text[2] not in text[0] else text[0],
            "composer": re.sub(r"\s*\([^)]*\)\s*$", "", composer).strip(),
            "composer_dates": dates.group(1) if dates else None,
            "detail": " · ".join(t for t in (text[5], text[8]) if t and t != "\xa0"),
            "instrument": re.sub(r"^for\s+", "", text[4]),
            "style": text[6] if text[6] != "\xa0" else "",          # Mutopia's own period: "Romantic"
            "licence": text[9] if len(text) > 9 else "",
            "formats": {k: v for k, v in links.items() if k in ("mid", "pdf", "ly")},
            "page": f"https://www.mutopiaproject.org/cgibin/piece-info.cgi?id={info.group(1)}" if info else MUTOPIA,
            "auto": "mid" in links or "ly" in links,
        })
    return out


def mutopia(query: str, get=_get) -> list[dict]:
    url = MUTOPIA + "?" + urllib.parse.urlencode({"searchingfor": query, "Instrument": "Piano"})
    return parse_mutopia(get(url).decode("utf-8", "replace"))


# --- IMSLP --------------------------------------------------------------------------------
IMSLP = "https://imslp.org/api.php"
_IMSLP_TITLE = re.compile(r"^(?P<work>.*) \((?P<last>[^,()]+), (?P<first>[^()]+)\)$")


def parse_imslp(data: dict) -> list[dict]:
    out = []
    for r in data.get("query", {}).get("search", []):
        m = _IMSLP_TITLE.match(r.get("title", ""))
        if not m:
            continue
        page = "https://imslp.org/wiki/" + urllib.parse.quote(r["title"].replace(" ", "_"))
        out.append({
            "source": "imslp", "ref": r["title"], "title": m["work"],
            "composer": f"{m['first']} {m['last']}".strip(), "composer_dates": None,
            "detail": "PDF scans; download on IMSLP, then import here", "instrument": "",
            "licence": "public domain (check the edition)", "formats": {}, "page": page, "auto": False,
        })
    return out


def imslp(query: str, get=_get) -> list[dict]:
    url = IMSLP + "?" + urllib.parse.urlencode({
        "action": "query", "list": "search", "srsearch": query, "srnamespace": 0,
        "srlimit": 20, "format": "json"})
    return parse_imslp(json.loads(get(url)))


SOURCES: dict = {}                     # name -> search(query, get=); filled by register() below


def search(query: str, sources=None, get=_get) -> list[dict]:
    """Search each source; automatic ones first, so what plays without help leads the list."""
    query = " ".join(query.split())[:120]
    if not query:
        return []
    out = []
    for name in sources or SOURCES:
        try:
            out += SOURCES[name](query, get=get)
        except Exception as e:                  # one source down mustn't empty the page
            LOG.warning("score search: %s: %s", name, e)
    return sorted(out, key=lambda i: not i["auto"])


# --- ASAP ---------------------------------------------------------------------------------
ASAP_TREE = "https://api.github.com/repos/fosfrancesco/asap-dataset/git/trees/master?recursive=1"
ASAP_RAW = "https://raw.githubusercontent.com/fosfrancesco/asap-dataset/master/"
ASAP_PAGE = "https://github.com/fosfrancesco/asap-dataset/tree/master/"
_ROMAN = ("", "I", "II", "III", "IV", "V", "VI", "VII", "VIII")


def _words(s: str) -> str:
    s = re.sub(r"(?i)\bop[._ ]*(\d)", r"Op. \1", s.replace("_", " "))
    s = re.sub(r"(?i)\bbwv\b", "BWV", s)
    s = re.sub(r"(?i)\bno (repeat|first repeat)\b", r"(no \1)", s)
    return " ".join(s.split())


def _singular(group: str) -> str:
    return re.sub(r"s\b", "", group, count=1) if re.search(r"(?i)(sonatas|ballades|etudes|polonaises|scherzos|preludes|"
                                                           r"rhapsodies|impromptus)\b", group) else group


def asap_title(group: str, leaf: str) -> str:
    """ASAP's folders ("Piano_Sonatas/28-2", "Fugue/bwv_846", "Etudes_op_10/12") as titles."""
    g, l = _words(group), _words(leaf)
    one = _singular(g).replace("Rhapsodie", "Rhapsody")
    m = re.fullmatch(r"(\d+)-(\d+)(.*)", l)
    if m:
        mv = _ROMAN[int(m[2])] if int(m[2]) < len(_ROMAN) else m[2]
        return f"{one} No. {m[1]}: {mv}{m[3]}"
    if re.match(r"BWV \d+", l):
        return f"{g}, {l}"
    m = re.fullmatch(r"(\d+)(.*)", l)
    if m:
        return f"{one} No. {m[1]}{m[2]}" if not m[2].strip() or m[2].startswith(" (") else f"{g}: {l}"
    return f"{g}: {l}"


def asap_scores(tree: dict) -> list[dict]:
    """<Composer>/[<Set>/]<Piece>/xml_score.musicxml -> one score each (solo piano, MusicXML)."""
    out = []
    for t in tree.get("tree", []):
        parts = t.get("path", "").split("/")
        if parts[-1] != "xml_score.musicxml" or len(parts) not in (3, 4):
            continue
        comp, leaf = parts[0], parts[-2]
        group = parts[1] if len(parts) == 4 else ""
        folder = t["path"].rsplit("/", 1)[0]
        out.append({"source": "asap", "ref": folder, "composer": comp.replace("_", " "), "composer_dates": None,
                    "title": asap_title(group, leaf) if group else _words(leaf),
                    # its set heads the works on the shelf; the shelf itself is the kind of piece
                    "detail": _words(group) if group else "", "group": "", "instrument": "Piano",
                    "licence": "CC BY-NC-SA 4.0 (ASAP dataset)", "formats": {"musicxml": ASAP_RAW + t["path"]},
                    "page": ASAP_PAGE + folder, "auto": True})
    return out


# --- the plugins ----------------------------------------------------------------------------
class Source:
    """A place sheet music comes from. To add one: subclass, fill in the words, implement search
    and (if the source can list everything it has) catalogue, and register() it. Items are the
    shape described at the top of this file, plus, from catalogue():
      "group"  a shelf within the composer when the source has one (a set, a genre), else ""
      "era"    baroque|classical|romantic|modern when the source says (else pianod works it out)
    Every item needs "source" (this plugin's name) and a "ref" unique within it."""

    name = ""              # the id items carry
    title = ""             # as people know it
    about = ""             # one line: what it holds
    home = ""              # its web page
    exact = False          # True: scores come as MusicXML (played as engraved, not read from a page)

    def search(self, query: str, get=_get) -> list[dict]:
        return []

    def catalogue(self, get=_get) -> list[dict] | None:
        """Everything this source has for the piano, or None if it can't be listed (search only).
        May take minutes and many requests: it runs in the background, about once a week."""
        return None


class OpenScore(Source):
    name, title, home, exact = "openscore", "OpenScore Lieder", "https://github.com/OpenScore/Lieder", True
    about = "Some 1,300 songs for voice and piano, engraved by volunteers and given to the public domain"

    def search(self, query, get=_get):
        return openscore(query, get=get)

    def catalogue(self, get=_get):
        songs = openscore_songs(json.loads(get(OPENSCORE_TREE)))
        try:                                     # the corpus's own list of its composers, for their dates
            dates = openscore_dates(get(OPENSCORE_COMPOSERS).decode("utf-8", "replace"))
        except Exception as e:
            LOG.warning("openscore: no composer dates: %s", e)
            dates = {}
        return [{**{k: v for k, v in s.items() if k != "_text"}, "group": "Lieder and songs",
                 "composer_dates": dates.get(_fold(s["composer"]))} for s in songs]


class Asap(Source):
    name, title, home, exact = "asap", "ASAP piano scores", "https://github.com/fosfrancesco/asap-dataset", True
    about = "Some 230 solo piano works from Bach to Prokofiev, as engraved scores"

    _kept = {"at": 0.0, "scores": []}

    def _all(self, get, now=time.time):
        if not self._kept["scores"] or now() - self._kept["at"] > TREE_TTL:
            self._kept.update(scores=asap_scores(json.loads(get(ASAP_TREE))), at=now())
        return self._kept["scores"]

    def search(self, query, get=_get):
        words = _fold(query).split()
        return [s for s in self._all(get) if all(w in _fold(f"{s['composer']} {s['title']}") for w in words)][:40]

    def catalogue(self, get=_get):
        return self._all(get)


class Mutopia(Source):
    name, title, home = "mutopia", "The Mutopia Project", "https://www.mutopiaproject.org"
    about = "Public-domain editions typeset by volunteers; the piano reads them from the printed page"
    PAGE, MAX_PAGES, PAUSE = 10, 200, 1.0

    def search(self, query, get=_get):
        return mutopia(query, get=get)

    def catalogue(self, get=_get, sleep=time.sleep):
        out, seen = [], set()
        for n in range(self.MAX_PAGES):
            url = MUTOPIA + "?" + urllib.parse.urlencode({"Instrument": "Piano", "startat": n * self.PAGE})
            found = parse_mutopia(get(url).decode("utf-8", "replace"))
            if not found:
                break
            for it in found:
                # what one piano can play: solo pieces and songs, not chamber music
                who = {w.strip().lower() for w in (it.get("instrument") or "").split(",")}
                if it["ref"] in seen or not who <= {"piano", "voice"} or "pdf" not in it["formats"]:
                    continue
                seen.add(it["ref"])
                style = (it.get("style") or "").lower()
                out.append({**it, "group": "Lieder and songs" if "voice" in who else "",
                            "era": style if style in ("baroque", "classical", "romantic", "modern") else None})
            sleep(self.PAUSE)                    # a volunteer project's server: one page a second
        return out


class Imslp(Source):
    name, title, home = "imslp", "IMSLP", "https://imslp.org"
    about = "Nearly everything, as scans; it lets people download, not programs, so it is searched and linked"

    def search(self, query, get=_get):
        return imslp(query, get=get)


PLUGINS: dict[str, Source] = {}


def register(source: Source) -> None:
    if not source.name:
        raise ValueError("a source needs a name")
    PLUGINS[source.name] = source
    SOURCES[source.name] = source.search


for _s in (OpenScore(), Asap(), Mutopia(), Imslp()):
    register(_s)
