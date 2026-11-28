"""The bookshelf: one browsable catalogue of the sheet music the sources hold (sources.py's plugins).

Browsing is by period, then composer, then a shelf within the composer (a genre or a set), then
the works: Romantic > Franz Schubert > Lieder and songs. The catalogue is gathered from every
plugin that can list what it has, in the background about once a week, and kept on disk
(scores/shelf.json), so browsing never waits on the network and works when a source is down.
A source that fails keeps the list it gave last time.

A catalogue item is a source's item (sources.py) with these added: "era", "composer" (as the
library spells it), "composer_slug", "dates", "group" and "exact" (it comes as MusicXML, so it is
played as engraved rather than read from a page).
"""

from __future__ import annotations

import logging
import os
import re
import threading
import time

from . import catalogue, catalogue_data, shelf_data, sources, store

LOG = logging.getLogger("pianod")
REFRESH = 7 * 24 * 3600
ERAS = [("baroque", "Baroque", "1600–1750"), ("classical", "Classical", "1750–1820"),
        ("romantic", "Romantic", "1820–1910"), ("modern", "Modern", "1900 –"),
        ("other", "Other", "undated")]
ERA_NAMES = {slug: name for slug, name, _ in ERAS}
OTHER = "Other pieces"
# a title's kind, in the order tried: the first word found names the shelf
GENRES = [("sonatina", "Sonatinas"), ("sonata", "Sonatas"), ("nocturne", "Nocturnes"), ("prelude", "Preludes"),
          ("praeludium", "Preludes"), ("fugue", "Fugues"), ("fuga", "Fugues"), ("invention", "Inventions"),
          ("mazurka", "Mazurkas"), ("polonaise", "Polonaises"), ("waltz", "Waltzes"), ("valse", "Waltzes"),
          ("walzer", "Waltzes"), ("etude", "Études"), ("study", "Études"), ("studies", "Études"),
          ("impromptu", "Impromptus"), ("ballade", "Ballades"), ("scherzo", "Scherzos"), ("variation", "Variations"),
          ("rhapsod", "Rhapsodies"), ("fantasi", "Fantasias"), ("fantasy", "Fantasias"), ("toccata", "Toccatas"),
          ("partita", "Suites and partitas"), ("suite", "Suites and partitas"), ("minuet", "Dances"),
          ("menuet", "Dances"), ("gavotte", "Dances"), ("gigue", "Dances"), ("sarabande", "Dances"),
          ("dance", "Dances"), ("tanz", "Dances"), ("polka", "Dances"), ("tango", "Dances"), ("rondo", "Rondos"),
          ("bagatelle", "Bagatelles"), ("intermezz", "Intermezzi"), ("barcarol", "Barcarolles"),
          ("berceuse", "Berceuses"), ("rag", "Rags"), ("march", "Marches"), ("song", "Lieder and songs"),
          ("lied", "Lieder and songs")]


def _slug(s: str) -> str:
    return re.sub(r"[^a-z0-9]+", "-", catalogue.ascii_fold(s).lower()).strip("-") or "unknown"


def genre_of(title: str) -> str:
    words = re.findall(r"[a-z]+", catalogue.ascii_fold(title).lower())
    for key, shelf in GENRES:
        if any(w.startswith(key) if len(key) > 3 else w == key or w == key + "s" for w in words):
            return shelf
    return OTHER


def era_of(born: int | None) -> str:
    if not born:
        return "other"
    return "baroque" if born < 1730 else "classical" if born < 1790 else "romantic" if born < 1870 else "modern"


def _born(dates: str | None) -> int | None:
    m = re.search(r"\b(1[4-9]\d\d|20\d\d)\b", dates or "")
    return int(m.group(1)) if m else None


_PEOPLE = {catalogue._key(n): (n, b, d) for n, b, d in shelf_data.PEOPLE}
_SPELLINGS = {catalogue._key(k): v for k, v in shelf_data.SPELLINGS.items()}
_SUFFIX = {"ii", "iii", "jr", "sr"}


def _family(name: str) -> str:
    """The family name's key: the last word that isn't "II" or "Jr."."""
    words = [w for w in name.split() if catalogue._key(w) not in _SUFFIX] or name.split() or [""]
    return catalogue._key(words[-1])


def _initials(name: str) -> str | None:
    """"C. Czerny" -> "C", "J. F. F. Burgmüller" -> "JFF"; None for a name that is spelt out."""
    m = re.fullmatch(r"((?:[^\W\d_]\.[\s-]*)+)(\S.*)", name.strip())
    return "".join(re.findall(r"[^\W\d_]", m.group(1))).upper() if m else None


def _fits(name: str, born: int | None, full: str, full_born: int | None) -> bool:
    """Could the initials spelling `name` be the person spelt out as `full`? Family name and first
    letter agree, and so do the birth years where both are known."""
    letters = _initials(name)
    if not letters or _initials(full) or _family(name) != _family(full):
        return False
    if catalogue.ascii_fold(full.strip())[:1].upper() != catalogue.ascii_fold(letters)[:1]:
        return False
    return not (born and full_born and born != full_born)


def _one(name: str, born: int | None, people) -> tuple | None:
    """The only one of people [(name, born, ...)] the initials could be, or None."""
    hits = [p for p in people if _fits(name, born, p[0], p[1])]
    return hits[0] if len(hits) == 1 else None


def _dates(born: int | None, died: int | None, given: str | None) -> str:
    if born and died:
        return f"{born}–{died}"
    given = re.sub(r"\s*-\s*", "–", (given or "").strip())
    return given if re.search(r"\d", given) else ""


def place(item: dict) -> dict:
    """A source's item, filed: its composer under one name however the source spells them, its
    period and its shelf. What the source said is kept as "composer_raw", so a kept list can be
    filed again when the names here improve."""
    raw = " ".join((item.get("composer_raw") or item.get("composer") or "Unknown composer").split())
    spelt = _SPELLINGS.get(catalogue._key(raw), raw)
    given_born = _born(item.get("composer_dates"))
    slug = None if catalogue._key(spelt) in _PEOPLE else \
        catalogue.find_composer(spelt) or catalogue.find_composer_by_initials(spelt)      # Mutopia's "F. F. Chopin"
    if slug and slug != catalogue.UNKNOWN:
        info = catalogue_data.COMPOSERS[slug]
        name, born, died, era = info["name"], info.get("born"), info.get("died"), info.get("era")
    else:
        person = _PEOPLE.get(catalogue._key(spelt)) or _one(spelt, given_born, _PEOPLE.values())
        name, born, died = person or (spelt, given_born, None)
        slug, era = _slug(name), None
    return {**item, "composer": name, "composer_raw": raw, "composer_slug": slug,
            "dates": _dates(born, died, item.get("composer_dates")),
            # a composer has one shelf: what the library knows, else their birth year, else the source's word
            "era": era or (era_of(born) if born else item.get("era") or "other"),
            "group": item.get("group") or genre_of(item.get("title") or ""),
            "exact": bool(sources.PLUGINS[item["source"]].exact) if item.get("source") in sources.PLUGINS else False}


def merge(items: list[dict]) -> list[dict]:
    """Across the sources: a composer one source gives by initials joins the same person another
    spells out ("S. Joplin" and "Scott Joplin"), when exactly one fits."""
    full = {}
    for i in items:
        if not _initials(i["composer"]):
            known = full.get(i["composer_slug"])
            if not known or (not known[1] and _born(i["dates"])):
                full[i["composer_slug"]] = (i["composer"], _born(i["dates"]), i)
    out = []
    for i in items:
        hit = _one(i["composer"], _born(i["dates"]), full.values()) if _initials(i["composer"]) else None
        if hit:
            as_ = hit[2]
            i = {**i, "composer": as_["composer"], "composer_slug": as_["composer_slug"],
                 "dates": as_["dates"] or i["dates"], "era": as_["era"]}
        out.append(i)
    return out


class Shelf:
    def __init__(self, root: str, plugins: dict | None = None, now=time.time):
        self.path = os.path.join(root, "scores", "shelf.json")
        os.makedirs(os.path.dirname(self.path), exist_ok=True)
        self.plugins = sources.PLUGINS if plugins is None else plugins
        self.now = now
        self.lock = threading.Lock()
        self.busy = False
        data = store.read_json(self.path, {})
        # filed again on every start: the names improve without asking the sources again
        self.items: list[dict] = merge([place(i) for i in data.get("items") or []])
        self.status: dict = data.get("sources") or {}       # name -> {at, count, error}

    # --- gathering ----------------------------------------------------------------------
    def stale(self) -> bool:
        listed = [n for n, p in self.plugins.items() if type(p).catalogue is not sources.Source.catalogue]
        return any(self.now() - (self.status.get(n) or {}).get("at", 0) > REFRESH for n in listed)

    def refresh(self, only: str | None = None) -> dict:
        """Ask every source that can list itself (or only one) for what it has. A source that fails
        keeps what it gave before, and says why."""
        with self.lock:
            if self.busy:
                return self.sources()
            self.busy = True
        try:
            for name, plugin in self.plugins.items():
                if only and name != only:
                    continue
                try:
                    found = plugin.catalogue()
                except Exception as e:           # one source down mustn't lose the others' shelves
                    LOG.warning("bookshelf: %s: %s", name, e)
                    with self.lock:
                        self.status[name] = {**(self.status.get(name) or {"at": 0, "count": 0}),
                                             "error": str(e)[:200], "tried": self.now()}
                    continue
                if found is None:
                    continue
                placed = [place({**it, "source": name}) for it in found if it.get("ref") and it.get("title")]
                with self.lock:
                    self.items = merge([i for i in self.items if i["source"] != name] + placed)
                    self.status[name] = {"at": self.now(), "count": len(placed), "error": None}
                    store.write_json(self.path, {"items": self.items, "sources": self.status})
            with self.lock:
                store.write_json(self.path, {"items": self.items, "sources": self.status})
        finally:
            self.busy = False
        return self.sources()

    def sources(self) -> dict:
        """The plugins, for the page: what each is, how much it gave and when."""
        with self.lock:
            return {"busy": self.busy, "sources": [
                {"name": n, "title": p.title, "about": p.about, "home": p.home, "exact": p.exact,
                 "listed": type(p).catalogue is not sources.Source.catalogue, **(self.status.get(n) or {})}
                for n, p in self.plugins.items()]}

    # --- browsing -----------------------------------------------------------------------
    def browse(self, path: list[str]) -> dict:
        """path: [] | [era] | [era, composer] | [era, composer, shelf] ->
        {"path": [{slug, name}], "nodes": [{slug, name, sub, count}], "items": [...]}"""
        if not isinstance(path, list) or len(path) > 3 or not all(isinstance(p, str) for p in path):
            raise ValueError("path is a list of up to three names: period, composer, shelf")
        with self.lock:
            items = list(self.items)
        crumbs, nodes, shown = [], [], []
        if not path:
            for slug, name, span in ERAS:
                mine = [i for i in items if i["era"] == slug]
                if mine:
                    nodes.append({"slug": slug, "name": name, "sub": span, "count": len(mine),
                                  "composers": len({i["composer_slug"] for i in mine})})
            return {"path": crumbs, "nodes": nodes, "items": shown, "total": len(items)}
        if path[0] not in ERA_NAMES:
            raise ValueError(f"no such period {path[0]!r} (there are {', '.join(ERA_NAMES)})")
        crumbs.append({"slug": path[0], "name": ERA_NAMES[path[0]]})
        items = [i for i in items if i["era"] == path[0]]
        if len(path) == 1:
            by: dict[str, list] = {}
            for i in items:
                by.setdefault(i["composer_slug"], []).append(i)
            nodes = [{"slug": s, "name": v[0]["composer"], "sub": v[0]["dates"], "count": len(v)} for s, v in by.items()]
            nodes.sort(key=lambda n: (_family(n["name"]), n["name"]))
            return {"path": crumbs, "nodes": nodes, "items": shown}
        items = [i for i in items if i["composer_slug"] == path[1]]
        if not items:
            raise ValueError(f"nothing by {path[1]!r} on the {ERA_NAMES[path[0]]} shelves")
        crumbs.append({"slug": path[1], "name": items[0]["composer"], "sub": items[0]["dates"]})
        groups: dict[str, list] = {}
        for i in items:
            groups.setdefault(i["group"], []).append(i)
        if len(path) == 2 and len(groups) > 1:
            nodes = [{"slug": _slug(g), "name": g, "sub": "", "count": len(v)} for g, v in groups.items()]
            nodes.sort(key=lambda n: (n["name"] == OTHER, n["name"]))
            return {"path": crumbs, "nodes": nodes, "items": shown}
        if len(path) == 3:
            group = next((g for g in groups if _slug(g) == path[2]), None)
            if group is None:
                raise ValueError(f"no shelf {path[2]!r} for {items[0]['composer']}")
            crumbs.append({"slug": path[2], "name": group})
            items = groups[group]
        key = lambda i: (catalogue.ascii_fold(i.get("detail") or "").lower(), _natural(i["title"]))  # noqa: E731
        return {"path": crumbs, "nodes": nodes, "items": sorted(items, key=key)}

    def run(self) -> None:
        """In its own thread: gather once if never gathered or stale, then look again each day."""
        while True:
            try:
                if self.stale():
                    self.refresh()
            except Exception:
                LOG.exception("bookshelf: couldn't gather")
            time.sleep(24 * 3600)


def _natural(s: str):
    return [int(t) if t.isdigit() else catalogue.ascii_fold(t).lower() for t in re.split(r"(\d+)", s)]
