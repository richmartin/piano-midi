import json

import pytest

from pianod import shelf, sources


class Fake(sources.Source):
    def __init__(self, name, items, exact=False):
        self.name, self.title, self.about, self.home, self.exact = name, name.title(), "", "", exact
        self.items, self.fail = items, None

    def catalogue(self, get=None):
        if self.fail:
            raise OSError(self.fail)
        return self.items


LIEDER = [{"ref": "lc1", "title": "Ständchen", "composer": "Franz Schubert", "detail": "Schwanengesang, D.957",
           "group": "Lieder and songs", "formats": {"mxl": "https://x/1.mxl"}, "auto": True},
          {"ref": "lc2", "title": "Der Erlkönig", "composer": "Franz Schubert", "detail": "",
           "group": "Lieder and songs", "formats": {"mxl": "https://x/2.mxl"}, "auto": True},
          {"ref": "lc3", "title": "Die Lotosblume", "composer": "Schumann, Robert", "detail": "Myrthen",
           "group": "Lieder and songs", "formats": {"mxl": "https://x/3.mxl"}, "auto": True}]
PIANO = [{"ref": "a/1", "title": "Impromptu Op. 90 No. 3", "composer": "Schubert", "formats": {"musicxml": "https://x/a"}},
         {"ref": "a/2", "title": "Fugue, BWV 846", "composer": "Bach", "group": "Fugue", "formats": {"musicxml": "https://x/b"}},
         {"ref": "a/3", "title": "Vocalise", "composer": "F. Abt", "composer_dates": "1819–1885", "formats": {"pdf": "https://x/c"}},
         {"ref": "a/4", "title": "A Tune", "composer": "N. Obody", "formats": {"pdf": "https://x/d"}},
         {"ref": "", "title": "no ref: dropped", "composer": "Bach"}]


@pytest.fixture
def s(tmp_path):
    plugins = {"lieder": Fake("lieder", LIEDER, exact=True), "piano": Fake("piano", PIANO),
               "searchonly": sources.Imslp()}
    sh = shelf.Shelf(str(tmp_path), plugins, now=lambda: 1e9)
    return sh


def test_gathered_from_every_listing_source_and_kept_on_disk(s, tmp_path, monkeypatch):
    monkeypatch.setitem(sources.PLUGINS, "lieder", s.plugins["lieder"])
    assert s.stale() and not s.items
    st = {x["name"]: x for x in s.refresh()["sources"]}
    assert st["lieder"]["count"] == 3 and st["piano"]["count"] == 4 and not st["searchonly"]["listed"]
    assert not s.stale()
    again = shelf.Shelf(str(tmp_path), s.plugins, now=lambda: 1e9 + 60)
    assert len(again.items) == 7 and not again.stale()
    assert shelf.Shelf(str(tmp_path), s.plugins, now=lambda: 1e9 + 8 * 86400).stale()        # a week on
    erl = next(i for i in again.items if i["ref"] == "lc2")
    assert erl["era"] == "romantic" and erl["composer_slug"] == "schubert" and erl["exact"] is True
    assert json.loads((tmp_path / "scores" / "shelf.json").read_text())["sources"]["piano"]["count"] == 4


def test_browsing_goes_period_composer_shelf_work(s):
    s.refresh()
    top = s.browse([])
    assert [(n["slug"], n["count"], n["composers"]) for n in top["nodes"]] == [
        ("baroque", 1, 1), ("romantic", 5, 3), ("other", 1, 1)]             # only the periods with something in
    romantic = s.browse(["romantic"])
    assert [n["name"] for n in romantic["nodes"]] == ["Franz Abt", "Franz Schubert", "Robert Schumann"] \
        or [n["name"] for n in romantic["nodes"]][1:] == ["Franz Schubert", "Robert Schumann"]
    schubert = s.browse(["romantic", "schubert"])
    assert [c["name"] for c in schubert["path"]] == ["Romantic", "Franz Schubert"]
    assert [(n["name"], n["count"]) for n in schubert["nodes"]] == [("Impromptus", 1), ("Lieder and songs", 2)]
    lieder = s.browse(["romantic", "schubert", "lieder-and-songs"])
    assert [i["title"] for i in lieder["items"]] == ["Der Erlkönig", "Ständchen"] and lieder["path"][2]["name"] == "Lieder and songs"
    schumann = s.browse(["romantic", "schumann"])                           # one shelf only: straight to the works
    assert not schumann["nodes"] and [i["title"] for i in schumann["items"]] == ["Die Lotosblume"]
    assert s.browse(["baroque", "bach-js"])["items"][0]["group"] == "Fugue"
    assert s.browse(["other"])["nodes"][0]["name"] == "N. Obody"


def test_a_wrong_turn_is_refused_by_name(s):
    s.refresh()
    for bad, why in ((["rococo"], "no such period"), (["romantic", "bach-js"], "nothing by"),
                     (["romantic", "schubert", "operas"], "no shelf"), ("romantic", "list"),
                     (["a", "b", "c", "d"], "up to three")):
        with pytest.raises(ValueError, match=why):
            s.browse(bad)


def test_a_source_that_fails_keeps_its_last_list_and_says_why(s):
    s.refresh()
    s.plugins["lieder"].fail = "github is down"
    s.plugins["piano"].items = PIANO[:1]
    st = {x["name"]: x for x in s.refresh()["sources"]}
    assert st["lieder"]["count"] == 3 and "github is down" in st["lieder"]["error"]
    assert st["piano"]["count"] == 1 and st["piano"]["error"] is None
    assert len(s.items) == 4
    assert {x["name"]: x for x in s.refresh(only="piano")["sources"]}["piano"]["count"] == 1


def test_genres_and_periods():
    assert shelf.genre_of("Nocturne, Op. 9, No. 2") == "Nocturnes" and shelf.genre_of("Étude Op. 10 No. 3") == "Études"
    assert shelf.genre_of("Maple Leaf Rag") == "Rags" and shelf.genre_of("Le Courage") == shelf.OTHER
    assert shelf.genre_of("Piano Sonata No. 14") == "Sonatas" and shelf.genre_of("Sonatina in G") == "Sonatinas"
    assert [shelf.era_of(y) for y in (1685, 1756, 1810, 1875, None)] == ["baroque", "classical", "romantic", "modern", "other"]


def test_asap_folders_become_titles_and_scores():
    t = sources.asap_title
    assert t("Piano_Sonatas", "28-2") == "Piano Sonata No. 28: II" and t("Fugue", "bwv_846") == "Fugue, BWV 846"
    assert t("Etudes_op_10", "12") == "Etude Op. 10 No. 12" and t("Ballades", "1") == "Ballade No. 1"
    assert t("Kreisleriana", "3") == "Kreisleriana No. 3" and t("Images_Book_1", "1_Reflets_dans_lEau").startswith("Images Book 1: 1 Reflets")
    assert t("Hungarian_Rhapsodies", "6") == "Hungarian Rhapsody No. 6"
    tree = {"tree": [{"path": "Chopin/Ballades/1/xml_score.musicxml"}, {"path": "Chopin/Ballades/1/midi_score.mid"},
                     {"path": "Ravel/Pavane/xml_score.musicxml"}, {"path": "README.md"}]}
    a, b = sources.asap_scores(tree)
    assert a["title"] == "Ballade No. 1" and a["detail"] == "Ballades" and shelf.place(a)["group"] == "Ballades" and a["ref"] == "Chopin/Ballades/1"
    assert a["formats"]["musicxml"].endswith("/master/Chopin/Ballades/1/xml_score.musicxml")
    assert b["title"] == "Pavane" and b["detail"] == "" and b["composer"] == "Ravel"


def test_mutopia_is_listed_page_by_page_and_only_what_a_piano_plays():
    def table(title, who, ref, style="Romantic"):
        cells = [title, "by F. Chopin (1810–1849)", "Op. 9", "", f"for {who}", "", style, "", "", "Public Domain"]
        return ('<table class="table-bordered result-table">' + "".join(f"<td>{c}</td>" for c in cells)
                + f'<td><a href="piece-info.cgi?id={ref}">More</a>'
                  f'<a href="https://www.mutopiaproject.org/ftp/x/{ref}-a4.pdf">A4</a></td></table>')
    pages = [table("Nocturne", "Piano", 1) + table("Trio", "Piano, Violin, Cello", 2),
             table("Song", "Voice, Piano", 3) + table("Nocturne", "Piano", 1), ""]
    asked = []

    def get(url):
        asked.append(url)
        return pages[len(asked) - 1].encode()

    got = sources.Mutopia().catalogue(get=get, sleep=lambda s: None)
    assert [(i["ref"], i["group"], i["era"]) for i in got] == [("1", "", "romantic"), ("3", "Lieder and songs", "romantic")]
    assert len(asked) == 3 and "startat=10" in asked[1]


def test_openscore_composer_dates_and_initials_file_people_properly():
    yaml = "# header\n123:\n  path: Faisst,_Clara\n  name: Clara Mathilda Faisst\n  gender: Female\n  born: 1872\n  died: 1948\n" \
           "456:\n  name: Somebody Living\n  born: 1990\n789:\n  name: No Dates\n"
    d = sources.openscore_dates(yaml)
    assert d == {"clara mathilda faisst": "1872–1948", "somebody living": "b. 1990"}
    faisst = shelf.place({"source": "openscore", "ref": "lc7", "title": "Lied", "composer": "Clara Mathilda Faisst",
                          "composer_dates": "1872–1948"})
    assert faisst["era"] == "modern" and faisst["dates"] == "1872–1948"
    chopin = shelf.place({"source": "mutopia", "ref": "9", "title": "Nocturne", "composer": "F. F. Chopin",
                          "composer_dates": "1810–1849", "era": "classical"})        # Mutopia's tag for the piece
    assert chopin["composer"] == "Frédéric Chopin" and chopin["era"] == "romantic"


# --- one composer, one name ---------------------------------------------------------------

def _p(composer, dates=None, source="mutopia", **more):
    return shelf.place({"source": source, "ref": "r", "title": "Piece", "composer": composer,
                        "composer_dates": dates, **more})


@pytest.mark.parametrize("spelt, dates, name, shown", [
    ("C. Czerny", "1791–1857", "Carl Czerny", "1791–1857"),                  # initials: family + first letter
    ("C. L. Hanon", "1819-1900", "Charles-Louis Hanon", "1819–1900"),        # the source's hyphen tidied
    ("J. F. F. Burgmüller", "1806–1874", "Friedrich Burgmüller", "1806–1874"),   # known by his second name
    ("F. Mendelssohn-Bartholdy", "1809–1847", "Felix Mendelssohn", "1809–1847"),  # the library's composer
    ("C.-V. Alkan", "1813–1888", "Charles-Valentin Alkan", "1813–1888"),
    ("J. Strauss Jr.", "1825–1899", "Johann Strauss II", "1825–1899"),
    ("L. Streabbog (J. L. Gobbaerts)", "1835–1886", "Louis Streabbog", "1835–1886"),
    ("Guy d’ Hardelot", None, "Guy d’Hardelot", "1858–1936"),
    ("Clara Schumann", None, "Clara Schumann", "1819–1896"),                 # and not Robert
    ("Fanny Hensel", None, "Fanny Hensel", "1805–1847"),
    ("Augusta Mary Anne Holmès", None, "Augusta Holmès", "1847–1903"),
])
def test_a_composer_has_one_name_however_a_source_spells_them(spelt, dates, name, shown):
    got = _p(spelt, dates)
    assert (got["composer"], got["dates"]) == (name, shown)
    assert got["composer_raw"] == spelt                                       # what the source said is kept


def test_the_same_person_from_two_sources_is_one_shelf():
    assert _p("S. Joplin", "1868–1917")["composer_slug"] == _p("Scott Joplin", "1868–1917", "openscore")["composer_slug"]
    assert _p("Clara Schumann")["era"] == "romantic" and _p("Fanny Hensel")["era"] == "romantic"
    assert _p("Clara Schumann")["composer_slug"] != _p("Schumann, Robert")["composer_slug"]


def test_initials_only_match_one_person_born_that_year():
    assert _p("C. Czerny", "1900–1950")["composer"] == "C. Czerny"            # another Czerny altogether
    assert _p("R. Kumar", "1988–")["composer"] == "R. Kumar"                  # nobody we know: left as given
    assert _p("Kruetzer", "?–?")["dates"] == ""                               # a source's "don't know" isn't dates


def test_initials_join_the_full_name_another_source_gave():
    """Nobody's table knows Zed Example; one source spells him out, another gives initials."""
    items = [_p("Zed Quincy Example", "1850–1900", "openscore"), _p("Z. Q. Example", "1850–1900"),
             _p("Z. Example", None), _p("Y. Example", "1850–1900"), _p("Z. Example", "1700–1750")]
    names = [i["composer"] for i in shelf.merge(items)]
    assert names == ["Zed Quincy Example"] * 3 + ["Y. Example", "Z. Example"]
    merged = shelf.merge(items)
    assert merged[1]["composer_slug"] == merged[0]["composer_slug"] and merged[2]["dates"] == "1850–1900"
    assert merged[2]["era"] == "romantic"
    assert shelf.merge(merged) == merged                                      # and again changes nothing
    two = [_p("Zed Example", "1850–1900", "openscore"), _p("Zoe Example", "1850–1900", "openscore"), _p("Z. Example")]
    assert shelf.merge(two)[2]["composer"] == "Z. Example"                    # two fit: neither


def test_a_shelf_gathered_before_is_filed_again_on_start(tmp_path):
    """A list kept on disk under an old spelling is tidied when pianod starts, without asking the sources."""
    old = {**_p("R. Kumar", "1988–"), "composer": "S. Joplin", "composer_raw": "S. Joplin", "composer_slug": "s-joplin",
           "composer_dates": "1868–1917"}
    legacy = {k: v for k, v in _p("C. Czerny", "1791–1857").items() if k != "composer_raw"}   # before composer_raw
    legacy["composer"] = "C. Czerny"
    (tmp_path / "scores").mkdir()
    (tmp_path / "scores" / "shelf.json").write_text(json.dumps({"items": [old, legacy], "sources": {}}))
    sh = shelf.Shelf(str(tmp_path), {})
    assert [i["composer"] for i in sh.items] == ["Scott Joplin", "Carl Czerny"]


def test_composers_sort_by_family_name_not_a_suffix(tmp_path):
    plugins = {"m": Fake("m", [{"ref": "1", "title": "Waltz", "composer": "J. Strauss Jr.", "composer_dates": "1825–1899"},
                               {"ref": "2", "title": "March", "composer": "J. P. Sousa", "composer_dates": "1854–1932"},
                               {"ref": "3", "title": "Song", "composer": "Robert Franz", "composer_dates": "1815–1892"}])}
    sh = shelf.Shelf(str(tmp_path), plugins)
    sh.refresh()
    assert [n["name"] for n in sh.browse(["romantic"])["nodes"]] == ["Robert Franz", "John Philip Sousa", "Johann Strauss II"]
