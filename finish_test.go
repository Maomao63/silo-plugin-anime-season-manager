package main

import (
	"testing"

	"github.com/Maomao63/silo-plugin-anime-season-manager/anilist"
	"github.com/Maomao63/silo-plugin-anime-season-manager/mapping"
	"github.com/Maomao63/silo-plugin-anime-season-manager/sonarr"
)

// media builds an AniList entry; prequels are AniList IDs.
func am(id int, format, status string, episodes int, prequels ...int) anilist.Media {
	m := anilist.Media{ID: id, Format: format, Status: status, Episodes: episodes}
	for _, p := range prequels {
		m.Relations.Edges = append(m.Relations.Edges, struct {
			RelationType string `json:"relationType"`
			Node         struct {
				ID     int    `json:"id"`
				Type   string `json:"type"`
				Format string `json:"format"`
			} `json:"node"`
		}{RelationType: "PREQUEL"})
		e := &m.Relations.Edges[len(m.Relations.Edges)-1]
		e.Node.ID, e.Node.Type = p, "ANIME"
	}
	return m
}

func sonarrSeries(tvdb int, seasons ...sonarr.SeasonStats) map[int]sonarr.Series {
	return map[int]sonarr.Series{tvdb: {ID: 1, TVDBID: tvdb, Seasons: seasons}}
}

func byID(ms ...anilist.Media) map[int]anilist.Media {
	out := map[int]anilist.Media{}
	for _, m := range ms {
		out[m.ID] = m
	}
	return out
}

func TestEvaluate(t *testing.T) {
	s1 := am(1, "TV", "FINISHED", 12)
	s2 := am(2, "TV", "FINISHED", 12, 1)
	film := am(3, "MOVIE", "FINISHED", 1)
	s2AfterFilm := am(4, "TV", "FINISHED", 12, 3)
	tests := []struct {
		name     string
		m        anilist.Media
		all      map[int]anilist.Media
		entries  map[int]mapping.Entry
		series   map[int]sonarr.Series
		complete bool
		reason   string
		expected int
	}{
		{"einfache Staffel", s1, byID(s1),
			map[int]mapping.Entry{1: {TVDBID: 400, TVDBSeason: 1}},
			sonarrSeries(400, sonarr.SeasonStats{Number: 1, FileCount: 12, TotalCount: 12}), true, "complete", 12},
		{"Folgenzahl gewachsen", s1, byID(s1),
			map[int]mapping.Entry{1: {TVDBID: 400, TVDBSeason: 1}},
			sonarrSeries(400, sonarr.SeasonStats{Number: 1, FileCount: 12, TotalCount: 13}), false, "12/13 episodes", 12},
		{"Sonarr kennt zu wenig", am(1, "TV", "FINISHED", 13), byID(am(1, "TV", "FINISHED", 13)),
			map[int]mapping.Entry{1: {TVDBID: 400, TVDBSeason: 1}},
			sonarrSeries(400, sonarr.SeasonStats{Number: 1, FileCount: 12, TotalCount: 12}), false, "Sonarr knows 12 of 13 episodes", 13},
		{"zusammengelegt", s2, byID(s1, s2),
			map[int]mapping.Entry{1: {TVDBID: 400, TVDBSeason: 1}, 2: {TVDBID: 400, TVDBSeason: 1}},
			sonarrSeries(400, sonarr.SeasonStats{Number: 1, FileCount: 24, TotalCount: 24}), true, "complete", 24},
		{"zusammengelegt, Staffel 2 fehlt in Sonarr", s2, byID(s1, s2),
			map[int]mapping.Entry{1: {TVDBID: 400, TVDBSeason: 1}, 2: {TVDBID: 400, TVDBSeason: 2}},
			sonarrSeries(400, sonarr.SeasonStats{Number: 1, FileCount: 24, TotalCount: 24}), true, "complete", 24},
		{"zusammengelegt, eine fehlt", s2, byID(s1, s2),
			map[int]mapping.Entry{1: {TVDBID: 400, TVDBSeason: 1}, 2: {TVDBID: 400, TVDBSeason: 1}},
			sonarrSeries(400, sonarr.SeasonStats{Number: 1, FileCount: 23, TotalCount: 24}), false, "23/24 episodes", 24},
		{"Vorgaenger ohne Folgenzahl", s2, byID(am(1, "TV", "FINISHED", 0), s2),
			map[int]mapping.Entry{1: {TVDBID: 400, TVDBSeason: 1}, 2: {TVDBID: 400, TVDBSeason: 1}},
			sonarrSeries(400, sonarr.SeasonStats{Number: 1, FileCount: 24, TotalCount: 24}), false, "episode count unknown", 0},
		{"laeuft noch", am(1, "TV", "RELEASING", 0), byID(am(1, "TV", "RELEASING", 0)),
			map[int]mapping.Entry{1: {TVDBID: 400, TVDBSeason: 1}},
			sonarrSeries(400, sonarr.SeasonStats{Number: 1, FileCount: 6, TotalCount: 6}), false, "still airing", 0},
		{"not in Sonarr", s1, byID(s1),
			map[int]mapping.Entry{1: {TVDBID: 400, TVDBSeason: 1}},
			sonarrSeries(999), false, "not in Sonarr", 0},
		{"keine Zuordnung", s1, byID(s1), map[int]mapping.Entry{},
			sonarrSeries(400), false, "no TVDB mapping", 0},
		{"Staffel 2 getrennt", s2, byID(s1, s2),
			map[int]mapping.Entry{1: {TVDBID: 400, TVDBSeason: 1}, 2: {TVDBID: 400, TVDBSeason: 2}},
			sonarrSeries(400, sonarr.SeasonStats{Number: 1, FileCount: 12, TotalCount: 12}, sonarr.SeasonStats{Number: 2, FileCount: 12, TotalCount: 12}),
			true, "complete", 12},
		{"Staffel 2 nur ueber Vorgaenger", s2, byID(s1, s2),
			map[int]mapping.Entry{1: {TVDBID: 400, TVDBSeason: 1}},
			sonarrSeries(400, sonarr.SeasonStats{Number: 1, FileCount: 12, TotalCount: 12}, sonarr.SeasonStats{Number: 2, FileCount: 12, TotalCount: 12}),
			true, "complete", 12},
		{"Film in der Kette", s2AfterFilm, byID(film, s2AfterFilm),
			map[int]mapping.Entry{4: {TVDBID: 400, TVDBSeason: 1}},
			sonarrSeries(400, sonarr.SeasonStats{Number: 1, FileCount: 12, TotalCount: 12}), true, "complete", 12},
		{"mehrere Staffeln, keine passt", s2, byID(s1, s2),
			map[int]mapping.Entry{2: {TVDBID: 400, TVDBSeason: 3}},
			sonarrSeries(400, sonarr.SeasonStats{Number: 1, FileCount: 12, TotalCount: 12}, sonarr.SeasonStats{Number: 2, FileCount: 12, TotalCount: 12}),
			false, "season cannot be matched", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v := evaluate(tc.m, tc.all, tc.entries, tc.series)
			if v.Complete != tc.complete || v.Reason != tc.reason || v.Expected != tc.expected {
				t.Fatalf("verdict = %+v, want complete=%v reason=%q expected=%d", v, tc.complete, tc.reason, tc.expected)
			}
		})
	}
}
