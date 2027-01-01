package main

import (
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/Maomao63/silo-plugin-anime-season-manager/radarr"
	"github.com/Maomao63/silo-plugin-anime-season-manager/sonarr"
)

// This file decides whether a title of TheTVDB or TMDB is an AniList anime.
// The rules were measured on the 200 series of fall 2026 and winter 2027:
// every match whose TVDB ID was already known was right.

// candidate is a title of another database.
type candidate struct {
	movie  bool
	titles []string
	date   string // YYYY-MM-DD or empty
	year   int    // 0: unknown
	genres []string
}

func seriesCandidate(s sonarr.Series) candidate {
	return candidate{titles: append([]string{s.Title}, s.AltTitles...), date: s.FirstAired, year: s.Year, genres: s.Genres}
}

func movieCandidate(m radarr.Movie) candidate {
	return candidate{movie: true, titles: append([]string{m.Title}, m.AltTitles...), date: m.InCinemas, year: m.Year, genres: m.Genres}
}

func resultCandidate(r searchResult) candidate {
	return candidate{movie: r.MediaType == "movie", titles: []string{r.Title}, date: r.ReleaseDate, year: r.Year}
}

// How certain a match is; 0 is none. From gradeDate on the start date agrees.
const (
	gradeUndated  = 1 // same title, the other side has no date yet
	gradeYear     = 2 // same title, about the same time
	gradeDate     = 3 // one title begins with the other, same start date
	gradeExact    = 4 // same title, same start date
	sameStartDays = 2 // time zones and advance screenings
)

var (
	reYear = regexp.MustCompile(`\(\s*(19|20)\d\d\s*\)\s*$`)
	// reSideStory: what is left of a longer title when it is a by-product
	// of the series that starts in the same week.
	reSideStory = regexp.MustCompile(`mini|pilot|omake|special|shorts|recap|ova|ミニ|特別|おまけ`)
)

// normTitle keeps letters and digits only, without accents, so punctuation,
// case, width and spacing do not matter. A trailing year is dropped.
func normTitle(s string) string {
	if n, ok := normCache.get(s); ok {
		return n
	}
	n := normalize(s)
	normCache.put(s, n)
	return n
}

// normCache keeps normalized titles. A library has tens of thousands, and every
// title of the page is compared with all of them.
var normCache titleCache

// maxNormCache is far above a library and the page together.
const maxNormCache = 200_000

type titleCache struct {
	mu sync.RWMutex
	m  map[string]string
}

func (c *titleCache) get(s string) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	n, ok := c.m[s]
	return n, ok
}

func (c *titleCache) put(s, n string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= maxNormCache {
		c.m = map[string]string{}
	}
	c.m[s] = n
}

func normalize(s string) string {
	s = reYear.ReplaceAllString(norm.NFKC.String(s), "")
	s = strings.ReplaceAll(strings.ToLower(s), "&", " and ")
	var b strings.Builder
	for _, r := range norm.NFD.String(s) {
		// Japanese voicing marks change the letter; accents do not.
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '\u3099' || r == '\u309a' {
			b.WriteRune(r)
		}
	}
	return norm.NFC.String(b.String())
}

func normAll(titles []string) []string {
	var out []string
	for _, t := range titles {
		if n := normTitle(t); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func (it *Item) allTitles() []string {
	return append([]string{it.Title, it.TitleRomaji, it.TitleNative}, it.titles...)
}

// queries lists the search texts: native first (the most exact), English,
// romaji, the extra text, then synonyms; at most max.
func (it *Item) queries(max int, extra string) []string {
	var out []string
	seen := map[string]bool{}
	for _, t := range append([]string{it.TitleNative, it.Title, it.TitleRomaji, extra}, it.titles...) {
		n := normTitle(t)
		if n == "" || len(t) > 200 || seen[n] || len(out) >= max {
			continue
		}
		seen[n] = true
		out = append(out, t)
	}
	return out
}

// daysApart is the distance of two full dates.
func daysApart(a, b string) (int, bool) {
	x, err1 := time.Parse(time.DateOnly, a)
	y, err2 := time.Parse(time.DateOnly, b)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	d := int(x.Sub(y).Hours() / 24)
	if d < 0 {
		d = -d
	}
	return d, true
}

// titleRelation tells whether two titles are equal, or one begins with the
// other (a subtitle was added or left out).
func titleRelation(own, other []string) (exact, prefix bool) {
	for _, a := range own {
		for _, b := range other {
			if a == b {
				return true, true
			}
			short, long := a, b
			if len(a) > len(b) {
				short, long = b, a
			}
			// Bytes: 8 Latin letters, or 5 Japanese ones.
			need := 8
			if short[0] >= 0x80 {
				need = 15
			}
			if len(short) >= need && strings.HasPrefix(long, short) && !reSideStory.MatchString(long[len(short):]) {
				prefix = true
			}
		}
	}
	return false, prefix
}

// sameHead tells whether two titles share the part before the subtitle:
// "Mera×Death: Shinigami to ..." and "Mera × Death: The Strange Love ...".
func sameHead(own, other []string) bool {
	for _, a := range own {
		for _, b := range other {
			ha, ta, okA := strings.Cut(a, ":")
			hb, tb, okB := strings.Cut(b, ":")
			if !okA || !okB || reSideStory.MatchString(normTitle(ta)) || reSideStory.MatchString(normTitle(tb)) {
				continue
			}
			if h := normTitle(ha); len(h) >= 8 && h == normTitle(hb) {
				return true
			}
		}
	}
	return false
}

// grade says how certain it is that the candidate is the anime.
func grade(it *Item, c candidate) int {
	return gradeNormed(it, normAll(it.allTitles()), c, normAll(c.titles))
}

// gradeNormed is grade with the normalized titles of both already at hand.
func gradeNormed(it *Item, own []string, c candidate, other []string) int {
	exact, prefix := titleRelation(own, other)
	days, dated := daysApart(it.Start, c.date)
	if !prefix {
		// The subtitle is translated differently, the start day is the same.
		if dated && days == 0 && isAnimation(c.genres) && sameHead(it.allTitles(), c.titles) {
			return gradeDate
		}
		return 0
	}
	if dated && days <= sameStartDays {
		if exact {
			return gradeExact
		}
		return gradeDate
	}
	if !exact {
		return 0
	}
	year := c.year
	if year == 0 && len(c.date) >= 4 {
		if d, err := time.Parse(time.DateOnly, c.date); err == nil {
			year = d.Year()
		}
	}
	if year == 0 {
		// Not dated yet. A sequel's namesake is an earlier season.
		// Only its own main title counts, not a synonym.
		if it.sequel {
			if own, _ := titleRelation(normAll([]string{it.Title, it.TitleRomaji, it.TitleNative}), other); !own {
				return 0
			}
		}
		return gradeUndated
	}
	// A film's date may be that of another country, a series' may not.
	if dated && !c.movie && (days > 100 || it.sequel && days > 14) {
		return 0
	}
	if d := it.Year - year; it.Year > 0 && (d == 0 || !it.sequel && (d == 1 || d == -1)) {
		return gradeYear
	}
	return 0
}

// best returns the index of the one entry with the highest grade, or -1 when
// none fits or two fit equally well. Without a matching start date an entry
// that names other genres than animation is a live-action namesake.
func best[T any](it *Item, list []T, conv func(T) candidate) int {
	all := make([]normed, len(list))
	for i, e := range list {
		c := conv(e)
		all[i] = normed{c, normAll(c.titles)}
	}
	return bestNormed(it, all)
}

// normed is a candidate with its titles normalized.
type normed struct {
	candidate
	norm []string
}

func bestNormed(it *Item, list []normed) int {
	own := normAll(it.allTitles())
	hit, top, tie, topDrawn := -1, 0, false, false
	for i, c := range list {
		g := gradeNormed(it, own, c.candidate, c.norm)
		if g == 0 || g < gradeDate && len(c.genres) > 0 && !isAnimation(c.genres) {
			continue
		}
		// TheTVDB has double entries; the one marked as animation counts.
		drawn := isAnimation(c.genres)
		switch {
		case g > top || g == top && drawn && !topDrawn:
			hit, top, tie, topDrawn = i, g, false, drawn
		case g == top && topDrawn && !drawn:
		case g == top:
			tie = true
		}
	}
	if tie {
		return -1
	}
	return hit
}

func isAnimation(genres []string) bool {
	for _, g := range genres {
		if strings.HasPrefix(strings.ToLower(g), "anim") {
			return true
		}
	}
	return false
}

// related reports a title similar enough to be worth a look by the user.
func related(it *Item, c candidate) bool {
	for _, a := range normAll(it.allTitles()) {
		for _, b := range normAll(c.titles) {
			short, long := a, b
			if len(a) > len(b) {
				short, long = b, a
			}
			if len(short) >= 6 && strings.Contains(long, short) || similarity(a, b) >= 0.6 {
				return true
			}
		}
	}
	return false
}

// similarity is the share of common letter pairs (Dice), 0 to 1.
func similarity(a, b string) float64 {
	pairs := map[string]int{}
	x, y := []rune(a), []rune(b)
	if len(x) < 2 || len(y) < 2 {
		return 0
	}
	for i := 0; i+1 < len(x); i++ {
		pairs[string(x[i:i+2])]++
	}
	common := 0
	for i := 0; i+1 < len(y); i++ {
		if p := string(y[i : i+2]); pairs[p] > 0 {
			pairs[p]--
			common++
		}
	}
	return 2 * float64(common) / float64(len(x)+len(y)-2)
}

// ---------- the whole library ----------

// libraryIndex answers which title of Sonarr's or Radarr's list an anime is.
// One page asks that several times per anime, so each answer is kept for as
// long as the list is the same.
type libraryIndex[T any] struct {
	mu   sync.Mutex
	of   map[int]T // kept, so that its address is not used again
	list []T
	all  []normed
	hits map[string]int
}

func (x *libraryIndex[T]) best(it *Item, library map[int]T, conv func(T) candidate) (hit T, ok bool) {
	key := strings.Join(append([]string{it.Start, strconv.Itoa(it.Year), strconv.FormatBool(it.sequel)}, it.allTitles()...), "\x00")
	x.mu.Lock()
	if x.hits == nil || reflect.ValueOf(x.of).Pointer() != reflect.ValueOf(library).Pointer() {
		x.of, x.hits = library, map[string]int{}
		x.list, x.all = make([]T, 0, len(library)), make([]normed, 0, len(library))
		for _, e := range library {
			c := conv(e)
			x.list, x.all = append(x.list, e), append(x.all, normed{c, normAll(c.titles)})
		}
	}
	list, all, hits := x.list, x.all, x.hits
	i, known := hits[key]
	x.mu.Unlock()
	if !known {
		i = bestNormed(it, all)
		x.mu.Lock()
		hits[key] = i
		x.mu.Unlock()
	}
	if i < 0 {
		return hit, false
	}
	return list[i], true
}

var (
	seriesIndex libraryIndex[sonarr.Series]
	moviesIndex libraryIndex[radarr.Movie]
)
