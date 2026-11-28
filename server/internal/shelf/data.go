package shelf

// Who is who on the bookshelf, beyond the composers the library of recordings already knows
// (package catalogue).
//
// The sources spell people their own way: Mutopia gives initials ("C. Czerny"), OpenScore full
// names but not always dates. people is one name and dates each; an initials spelling finds its
// person by family name, first letter and birth year without being listed. spellings is for the
// spellings that rule can't reach (a different family name, a second name they went by, a
// suffix). The rules are in shelf.go.

// person is a name as shown, with the years they were born and died (0: not known).
type person struct {
	name       string
	born, died int
}

var people = []person{
	{"Franz Abt", 1819, 1885},
	{"Adolphe Adam", 1803, 1856},
	{"Johann André", 1741, 1799},
	{"Joseph Ascher", 1829, 1869},
	{"Ann Mounsey Bartholomew", 1811, 1891},
	{"Jiří Antonín Benda", 1722, 1795},
	{"Jacques Blumenthal", 1829, 1908},
	{"Mel Bonis", 1858, 1937},
	{"Harold Boulton", 1859, 1935},
	{"Friedrich Burgmüller", 1806, 1874},
	{"Harry Thacker Burleigh", 1866, 1949},
	{"Carl Czerny", 1791, 1857},
	{"Jan Ladislav Dussek", 1760, 1812},
	{"Charles-Louis Hanon", 1819, 1900},
	{"Guy d’Hardelot", 1858, 1936},
	{"Fanny Hensel", 1805, 1847},
	{"Augusta Holmès", 1847, 1903},
	{"Charles Hunter", 1876, 1906},
	{"Feliks Janiewicz", 1762, 1848},
	{"Scott Joplin", 1868, 1917},
	{"Friedrich Kuhlau", 1786, 1832},
	{"Jane Bianchi Lacy", 1776, 1858},
	{"Liliʻuokalani", 1838, 1917},
	{"Ludwig Minkus", 1826, 1917},
	{"August Eberhard Müller", 1767, 1817},
	{"Johann Pachelbel", 1653, 1706},
	{"Alfred H. Pease", 1838, 1882},
	{"Dora Pejačević", 1885, 1923},
	{"Ignaz Pleyel", 1757, 1831},
	{"Clara Schumann", 1819, 1896},
	{"William Smallwood", 1831, 1897},
	{"John Philip Sousa", 1854, 1932},
	{"Alexei Stanchinsky", 1888, 1914},
	{"Johann Strauss II", 1825, 1899},
	{"Louis Streabbog", 1835, 1886},
	{"Pauline Thys", 1835, 1909},
	{"Tom Turpin", 1873, 1922},
	{"Giuseppe Verdi", 1813, 1901},
	{"Johann Baptist Wanhal", 1739, 1813},
}

// a source's spelling -> the name above, or the library's
var spellings = map[string]string{
	"F. Mendelssohn-Bartholdy":                   "Felix Mendelssohn",
	"C.-V. Alkan":                                "Charles-Valentin Alkan",
	"J. Strauss Jr.":                             "Johann Strauss II",
	"L. Streabbog (J. L. Gobbaerts)":             "Louis Streabbog",
	"J. F. F. Burgmüller":                        "Friedrich Burgmüller",
	"D. Pejacsevich":                             "Dora Pejačević",
	"Yaniewicz":                                  "Feliks Janiewicz",
	"I. J. Pleyel":                               "Ignaz Pleyel",
	"Guy d’ Hardelot":                            "Guy d’Hardelot",
	"Guy d' Hardelot":                            "Guy d’Hardelot",
	"Augusta Mary Anne Holmès":                   "Augusta Holmès",
	"Queen of the Hawaiian Islands Liliuokalani": "Liliʻuokalani",
}
