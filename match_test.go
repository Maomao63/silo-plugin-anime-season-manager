package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/Maomao63/silo-plugin-anime-season-manager/sonarr"
)

func largeLibrary(from int) map[int]sonarr.Series {
	out := map[int]sonarr.Series{}
	for i := range 1100 {
		sr := sonarr.Series{ID: i + 1, TVDBID: from + i, Title: fmt.Sprintf("Anime Title %d", i), Year: 2020, FirstAired: "2020-01-05", Monitored: true,
			Genres: []string{"Animation"}, Seasons: []sonarr.SeasonStats{{Number: 1, Monitored: true}}}
		for k := range 15 {
			sr.AltTitles = append(sr.AltTitles, fmt.Sprintf("別のタイトル Another Lång Title %d %d", i, k))
		}
		out[sr.TVDBID] = sr
	}
	return out
}

// Silo cuts the page off after 10 seconds. Comparing three seasons with a
// large library once took 27 seconds.
func TestLargeLibraryIsFast(t *testing.T) {
	library := largeLibrary(1000)
	var items []*Item
	for i := range 300 {
		title := fmt.Sprintf("Unknown Title %d", i)
		items = append(items, &Item{AniListID: i, Format: "TV", Title: title, TitleRomaji: "Romaji " + title, Start: "2027-01-05", Year: 2027,
			titles: []string{title, "Romaji " + title, "知らない" + title, "Synonym " + title, "Other " + title}})
	}
	s := newServer()
	began := time.Now()
	for range 2 {
		s.applyMatches(items, arrLists{series: library})
		s.applySonarrLists(items, library)
		applyDirect(items, library, nil)
		s.applyLinks(items, arrLists{series: library})
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("took %v", took)
	}
}

// Kept answers belong to one list: a new one is looked at again.
func TestAnswersFollowTheLibrary(t *testing.T) {
	it := &Item{AniListID: 1, Format: "TV", Title: "Anime Title 7", Start: "2020-01-05", Year: 2020}
	for _, from := range []int{1000, 5000} {
		library := largeLibrary(from)
		for range 2 {
			if sr, season, ok := findSonarr(it, library); !ok || sr.TVDBID != from+7 || season != 1 {
				t.Errorf("%v %d %d", ok, sr.TVDBID, season)
			}
		}
	}
	if _, _, ok := findSonarr(it, map[int]sonarr.Series{1: {TVDBID: 1, Title: "Something else"}}); ok {
		t.Error("found in a list without it")
	}
}
