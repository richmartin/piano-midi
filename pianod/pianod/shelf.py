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

from . import catalogue, catalogue_data, sources, store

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


def place(item: dict) -> dict:
    """A source's item, filed: its composer as the library knows them, its period and its shelf."""
    slug = catalogue.find_composer(item.get("composer") or "") \
        or catalogue.find_composer_by_initials(item.get("composer") or "")       # Mutopia's "F. F. Chopin"
    if slug:
        info = catalogue_data.COMPOSERS[slug]
        name, born, died, era = info["name"], info.get("born"), info.get("died"), info.get("era")
    else:
        name = " ".join((item.get("composer") or "Unknown composer").split())
        slug, born, died, era = _slug(name), _born(item.get("composer_dates")), None, None
    dates = f"{born}–{died}" if born and died else item.get("composer_dates") or ""
    return {**item, "composer": name, "composer_slug": slug, "dates": dates,
            # a composer has one shelf: what the library knows, else their birth year, else the source's word
            "era": era or (era_of(born) if born else item.get("era") or "other"),
            "group": item.get("group") or genre_of(item.get("title") or ""),
            "exact": bool(sources.PLUGINS[item["source"]].exact) if item.get("source") in sources.PLUGINS else False}


class Shelf:
    def __init__(self, root: str, plugins: dict | None = None, now=time.time):
        self.path = os.path.join(root, "scores", "shelf.json")
        os.makedirs(os.path.dirname(self.path), exist_ok=True)
        self.plugins = sources.PLUGINS if plugins is None else plugins
        self.now = now
        self.lock = threading.Lock()
        self.busy = False
        data = store.read_json(self.path, {})
        self.items: list[dict] = data.get("items") or []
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
                    self.items = [i for i in self.items if i["source"] != name] + placed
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
            nodes.sort(key=lambda n: catalogue.ascii_fold(n["name"].split()[-1]).lower())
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
