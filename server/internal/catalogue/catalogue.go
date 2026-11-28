// Package catalogue knows the composers of the piano's library: one name, dates and period for
// each, and every spelling a source has used for them ("Mndlsn", "Albeniz, Isaac", "F. F. Chopin").
//
// The knowledge is pianod's catalogue_data.COMPOSERS table, carried over by gen.py into
// composers.json rather than retyped; this package holds only the rules for finding somebody in
// it. Matching ignores case, accents, spaces and punctuation.
package catalogue

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Composer is one person in the table. Born and Died are 0 and Era is "" where the table does
// not say (the unknown composer, and a few whose dates nobody has).
type Composer struct {
	Slug, Name, First, Short string
	Born, Died               int
	Era                      string
}

// Unknown is the slug of the composer that stands for "nobody we can name". Find returns it for
// the spellings that mean that ("Unknown Composer", "Unknown", and no name at all).
const Unknown = "unknown"

//go:embed composers.json
var composersJSON []byte

// entry is a composer with what the lookups need beyond what callers see.
type entry struct {
	Composer
	aliases []string
}

var (
	composers []entry        // in the table's order, the unknown composer last
	bySlug    map[string]int // slug -> place in composers
	index     map[string]int // Key(spelling) -> place in composers
)

func init() {
	var err error
	if composers, err = readTable(composersJSON); err != nil {
		// the table is compiled in: this can only be a build that embedded a broken file
		panic("catalogue: composers.json: " + err.Error())
	}
	composers = append(composers, entry{
		Composer: Composer{Slug: Unknown, Name: "Unknown composer", Short: "Unknown"},
		aliases:  []string{"Unknown Composer", "Unknown", ""},
	})
	bySlug = make(map[string]int, len(composers))
	for i, c := range composers {
		bySlug[c.Slug] = i
	}
	index = buildIndex(composers)
}

// readTable reads composers.json keeping the order it is written in. The order matters (the
// first composer to claim a spelling keeps it), and a Go map would lose it.
func readTable(raw []byte) ([]entry, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, fmt.Errorf("not a JSON object (%v)", err)
	}
	var out []entry
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		slug, _ := tok.(string)
		var c struct {
			Name, First, Short string
			Born, Died         *int
			Era                *string
			Aliases            []string
		}
		if err := dec.Decode(&c); err != nil {
			return nil, fmt.Errorf("%s: %w", slug, err)
		}
		e := entry{Composer: Composer{Slug: slug, Name: c.Name, First: c.First, Short: c.Short}, aliases: c.Aliases}
		if c.Born != nil {
			e.Born = *c.Born
		}
		if c.Died != nil {
			e.Died = *c.Died
		}
		if c.Era != nil {
			e.Era = *c.Era
		}
		out = append(out, e)
	}
	return out, nil
}

// AsciiFold is the string in plain ASCII: accented letters lose their accents ("Dvořák" is
// "Dvorak"), and what has no ASCII form is dropped (the ʻokina of "Liliʻuokalani", a curly
// apostrophe, and also "ł", for which Unicode offers no plain letter).
//
// It gives what Python's unicodedata.normalize("NFKD", s).encode("ascii", "ignore") gives, which
// is what made the slugs and keys already on disk and in the page's links. Go's standard library
// has no normalisation, so the answers for Latin letters and punctuation come from a table
// written out of Python itself (foldtable.go).
func AsciiFold(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x80 {
			b.WriteRune(r)
		} else {
			b.WriteString(asciiFold[r]) // nothing for a character with no ASCII form
		}
	}
	return b.String()
}

// StripAccents is the string without its accents but otherwise as it was ("Ständchen" is
// "Standchen", "Straße" stays): for finding a title typed without them. Python's NFD
// normalisation with the combining marks dropped.
func StripAccents(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch plain, ok := plainFold[r]; {
		case ok:
			b.WriteString(plain)
		case r >= 0x0300 && r <= 0x036F:
			// an accent written as a character of its own, after its letter
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

var notKey = regexp.MustCompile(`[^a-z0-9]`)

// Key is what two spellings of one name share: accents, case, spaces and punctuation don't count.
func Key(s string) string {
	return notKey.ReplaceAllString(strings.ToLower(AsciiFold(s)), "")
}

// family is the name without the given names: "Ludwig van Beethoven" is "van Beethoven".
func family(c Composer) string {
	if c.First != "" && strings.HasPrefix(c.Name, c.First) {
		return strings.TrimSpace(c.Name[len(c.First):])
	}
	return c.Name
}

// familyKey is the key of the last word of the family name ("beethoven"), or "" for no name.
func familyKey(c Composer) string {
	words := strings.Fields(family(c))
	if len(words) == 0 {
		return ""
	}
	return Key(words[len(words)-1])
}

// buildIndex files every composer under each spelling they have: the name, the slug, the
// aliases, "Family, First", and the bare family name when only one composer has it. The first
// to claim a spelling keeps it.
func buildIndex(table []entry) map[string]int {
	idx := map[string]int{}
	claim := func(name string, i int) {
		if _, taken := idx[Key(name)]; !taken {
			idx[Key(name)] = i
		}
	}
	type holders struct{ first, n int }
	families := map[string]*holders{}
	var order []string
	for i, c := range table {
		claim(c.Name, i)
		claim(c.Slug, i)
		for _, a := range c.aliases {
			claim(a, i)
		}
		if c.First != "" {
			claim(family(c.Composer)+", "+c.First, i)
		}
		k := familyKey(c.Composer)
		if families[k] == nil {
			families[k] = &holders{first: i}
			order = append(order, k)
		}
		families[k].n++
	}
	for _, k := range order {
		if families[k].n == 1 {
			if _, taken := idx[k]; !taken {
				idx[k] = families[k].first
			}
		}
	}
	return idx
}

var inBrackets = regexp.MustCompile(`\(.*?\)`)

// Find is the composer a name means, by any spelling the table knows, with or without dates:
// "Niemann, Walter (1876 -1953)" is Niemann. The unknown composer is found like any other (its
// Slug is Unknown), so a caller that wants a real person checks for it.
func Find(name string) (Composer, bool) {
	if i, ok := index[Key(name)]; ok {
		return composers[i].Composer, true
	}
	if i, ok := index[Key(inBrackets.ReplaceAllString(name, ""))]; ok {
		return composers[i].Composer, true
	}
	return Composer{}, false
}

var initialsName = regexp.MustCompile(`^((?:[A-Z]\.\s*)+)((?:(?:van|von|de|del|di|du|le|la|da)\s+)*)(\S.*)$`)

// FindByInitials reads "F. F. Chopin", "J. S. Bach", "L. van Beethoven" (Mutopia's style): the
// composer whose family name matches and whose first name starts with the first initial, if
// exactly one does. J. S. and W. F. Bach stay apart, and a name that fits two composers matches
// neither. Only the first initial decides: the table gives Chopin one first name, Mutopia two.
func FindByInitials(name string) (Composer, bool) {
	m := initialsName.FindStringSubmatch(strings.TrimSpace(name))
	if m == nil {
		return Composer{}, false
	}
	initial := m[1][:1]
	want := Key(m[3])
	hit, hits := 0, 0
	for i, c := range composers {
		if familyKey(c.Composer) != want {
			continue
		}
		first := c.First
		if first == "" {
			first = "x" // nobody's initial: a composer with no first name is never found this way
		}
		if folded := AsciiFold(first); folded != "" && strings.ToUpper(folded[:1]) == initial {
			hit = i
			hits++
		}
	}
	if hits != 1 {
		return Composer{}, false
	}
	return composers[hit].Composer, true
}

// Canonical is the table's name for a composer however it is spelt, or the spelling as it came
// when the table doesn't know them.
func Canonical(name string) string {
	c, ok := Find(name)
	if !ok {
		c, ok = FindByInitials(name)
	}
	if !ok || c.Slug == Unknown {
		return name
	}
	return c.Name
}
