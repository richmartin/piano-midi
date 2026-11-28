package catalogue

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

// slug is the bookshelf's slug rule (shelf.slug), repeated here so every name in the tables is
// held to what Python makes of it.
func slug(s string) string {
	out := strings.Trim(regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(AsciiFold(s)), "-"), "-")
	if out == "" {
		return "unknown"
	}
	return out
}

func TestEveryNameFoldsAsPythonFoldsIt(t *testing.T) {
	raw, err := os.ReadFile("testdata/names.json")
	if err != nil {
		t.Fatal(err)
	}
	var names []struct{ S, Fold, Key, Slug, Plain string }
	if err := json.Unmarshal(raw, &names); err != nil {
		t.Fatal(err)
	}
	if len(names) < 200 {
		t.Fatalf("only %d names: has gen.py been run?", len(names))
	}
	for _, n := range names {
		if got := AsciiFold(n.S); got != n.Fold {
			t.Errorf("AsciiFold(%q) = %q, Python gives %q", n.S, got, n.Fold)
		}
		if got := Key(n.S); got != n.Key {
			t.Errorf("Key(%q) = %q, Python gives %q", n.S, got, n.Key)
		}
		if got := slug(n.S); got != n.Slug {
			t.Errorf("slug(%q) = %q, Python gives %q", n.S, got, n.Slug)
		}
		if got := strings.ToLower(StripAccents(n.S)); got != n.Plain {
			t.Errorf("StripAccents(%q) lowered = %q, Python gives %q", n.S, got, n.Plain)
		}
	}
}

func TestFoldingNames(t *testing.T) {
	for _, c := range []struct{ in, fold, key string }{
		{"Dora Pejačević", "Dora Pejacevic", "dorapejacevic"},
		{"Liliʻuokalani", "Liliuokalani", "liliuokalani"},
		{"Friedrich Burgmüller", "Friedrich Burgmuller", "friedrichburgmuller"},
		{"Antonín Dvořák", "Antonin Dvorak", "antonindvorak"},
		{"Isaac Albéniz", "Isaac Albeniz", "isaacalbeniz"},
		{"Guy d’Hardelot", "Guy dHardelot", "guydhardelot"},
		{"Bach, J.S.", "Bach, J.S.", "bachjs"},
		{"Ständchen, D.889", "Standchen, D.889", "standchend889"},
		{"étude", "etude", "etude"},                                    // an accent given as its own character
		{"Witold Lutosławski", "Witold Lutosawski", "witoldlutosawski"}, // Python has no ASCII for ł: it goes
		{"ﬁn ½ №1", "fin 12 No1", "fin12no1"},
		{"日本", "", ""},
		{"", "", ""},
		{"bad \xff byte", "bad  byte", "badbyte"},
	} {
		if got := AsciiFold(c.in); got != c.fold {
			t.Errorf("AsciiFold(%q) = %q, want %q", c.in, got, c.fold)
		}
		if got := Key(c.in); got != c.key {
			t.Errorf("Key(%q) = %q, want %q", c.in, got, c.key)
		}
	}
	for in, want := range map[string]string{"Ständchen": "Standchen", "Dvořák": "Dvorak", "Lutosławski": "Lutosławski",
		"étude": "etude", "Straße": "Straße", "": ""} {
		if got := StripAccents(in); got != want {
			t.Errorf("StripAccents(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTheTableIsTheOnePythonHas(t *testing.T) {
	raw, err := os.ReadFile("composers.json")
	if err != nil {
		t.Fatal(err)
	}
	var table map[string]struct {
		Name, Key string
		Born      int
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	if len(table) < 100 {
		t.Fatalf("only %d composers", len(table))
	}
	for s, want := range table {
		if got := Key(want.Name); got != want.Key {
			t.Errorf("Key(%q) = %q, Python gives %q", want.Name, got, want.Key)
		}
		c, ok := Find(want.Name)
		if !ok || c.Slug != s || c.Name != want.Name || c.Born != want.Born {
			t.Errorf("Find(%q) = %+v, %v; want %s", want.Name, c, ok, s)
		}
		if c, ok := Find(s); !ok || c.Slug != s {
			t.Errorf("Find(%q) by its slug = %+v, %v", s, c, ok)
		}
	}
	if c, _ := Find("mozart"); c != (Composer{Slug: "mozart", Name: "Wolfgang Amadeus Mozart", First: "Wolfgang Amadeus",
		Short: "Mozart", Born: 1756, Died: 1791, Era: "classical"}) {
		t.Errorf("mozart = %+v", c)
	}
}

func TestFindByAnySpelling(t *testing.T) {
	for raw, want := range map[string]string{
		"Schbrt": "schubert", "Franz Schubert": "schubert", "Schmnn": "schumann", "Schmn": "schumann",
		"Saens": "saint-saens", "St": "saint-saens", "Tchvsky": "tchaikovsky", "Mzkwski": "moszkowski",
		"Korsakoff": "rimsky-korsakov", "Ltizky": "leschetizky", "Scarlatti, D": "scarlatti-d",
		"Scarlatti, A": "scarlatti-a", "Sibelius, Jean (1865- 1957)": "sibelius", "Faure, Gabriel": "faure",
		"Schumann, Robert": "schumann", "Bach": "bach-js", "Bach, W.F": "bach-wf", "Mndlsn": "mendelssohn",
		"Albeniz, Isaac": "albeniz", "ALBÉNIZ": "albeniz", "Chopin": "chopin", // a family name only one composer has
		"Scarlatti":        "scarlatti-d", // two of them: the table says which a bare "Scarlatti" is
		"Unknown Composer": Unknown, "": Unknown, "(anon.)": Unknown,
	} {
		if c, ok := Find(raw); !ok || c.Slug != want {
			t.Errorf("Find(%q) = %q, %v; want %q", raw, c.Slug, ok, want)
		}
	}
	for _, raw := range []string{"Zed Example", "Clara Mathilda Faisst", "F. F. Chopin"} {
		if c, ok := Find(raw); ok {
			t.Errorf("Find(%q) = %q, want nobody", raw, c.Slug)
		}
	}
	if c, _ := Find(""); c.Name != "Unknown composer" || c.Short != "Unknown" || c.Born != 0 || c.Era != "" {
		t.Errorf("the unknown composer = %+v", c)
	}
}

func TestFindByInitials(t *testing.T) {
	for raw, want := range map[string]string{
		"F. F. Chopin": "chopin", "J. S. Bach": "bach-js", "W. F. Bach": "bach-wf", "L. van Beethoven": "beethoven",
		"  F.Chopin ": "chopin", "C. Debussy": "debussy", "D. Scarlatti": "scarlatti-d", "A. Scarlatti": "scarlatti-a",
		"B. Bartok": "bartok",
	} {
		if c, ok := FindByInitials(raw); !ok || c.Slug != want {
			t.Errorf("FindByInitials(%q) = %q, %v; want %q", raw, c.Slug, ok, want)
		}
	}
	for _, raw := range []string{"Chopin", "Frédéric Chopin", "X. Chopin", "C. Bach", "Z. Example", "f. chopin", "F.", "", "F. "} {
		if c, ok := FindByInitials(raw); ok {
			t.Errorf("FindByInitials(%q) = %q, want nobody", raw, c.Slug)
		}
	}
}

func TestCanonical(t *testing.T) {
	for raw, want := range map[string]string{
		"Chopin, Frederic": "Frédéric Chopin", "F. F. Chopin": "Frédéric Chopin", "Schbrt": "Franz Schubert",
		"Erik Satie": "Erik Satie", "Zed Example": "Zed Example", "Unknown": "Unknown", "": "",
	} {
		if got := Canonical(raw); got != want {
			t.Errorf("Canonical(%q) = %q, want %q", raw, got, want)
		}
	}
}
