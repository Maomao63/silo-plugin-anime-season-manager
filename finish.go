package main

import (
	"fmt"

	"github.com/Maomao63/silo-plugin-anime-season-manager/anilist"
	"github.com/Maomao63/silo-plugin-anime-season-manager/mapping"
	"github.com/Maomao63/silo-plugin-anime-season-manager/sonarr"
)

// Verdict says whether an anime's season is complete in Sonarr.
type Verdict struct {
	Complete     bool
	Reason       string // short; "complete" when Complete
	TVDBID       int
	SonarrSeason int
	Have         int // episodes with a file in that Sonarr season
	Total        int // episodes Sonarr knows in that season
	Expected     int // AniList episodes of the chain parts in that season
}

// seriesFormats are the formats that form a series' season chain.
var seriesFormats = map[string]bool{"TV": true, "TV_SHORT": true, "ONA": true}

// tvdbTarget finds the TVDB series and season of an anime: from its own
// mapping entry, else from a direct prequel's entry (season + 1, 0 when the
// prequel's season is unknown).
func tvdbTarget(m anilist.Media, entries map[int]mapping.Entry) (tvdbID, season int, ok bool) {
	if e, found := entries[m.ID]; found && e.TVDBID > 0 {
		return e.TVDBID, e.TVDBSeason, true
	}
	for _, p := range m.Prequels() {
		e, found := entries[p]
		if !found || e.TVDBID == 0 {
			continue
		}
		if e.TVDBSeason > 0 {
			return e.TVDBID, e.TVDBSeason + 1, true
		}
		return e.TVDBID, 0, true
	}
	return 0, 0, false
}

// chain returns the anime and its prequels (recursively) that belong to the
// same TVDB series: series formats only, stopping at a prequel mapped to a
// different TVDB series, a film or special, an unknown prequel, or a cycle.
func chain(m anilist.Media, byID map[int]anilist.Media, entries map[int]mapping.Entry, tvdbID int) []anilist.Media {
	out := []anilist.Media{m}
	seen := map[int]bool{m.ID: true}
	cur := m
	for {
		var next *anilist.Media
		for _, p := range cur.Prequels() {
			pm, ok := byID[p]
			if !ok || seen[p] || !seriesFormats[pm.Format] {
				continue
			}
			if e, mapped := entries[p]; mapped && e.TVDBID > 0 && e.TVDBID != tvdbID {
				continue
			}
			next = &pm
			break
		}
		if next == nil {
			return out
		}
		seen[next.ID] = true
		out = append(out, *next)
		cur = *next
	}
}

// evaluate decides whether the anime's season is complete in Sonarr. Only a
// finished AniList season whose Sonarr season has a file for every episode,
// and at least as many episodes as AniList counts, is complete.
func evaluate(m anilist.Media, byID map[int]anilist.Media, entries map[int]mapping.Entry, series map[int]sonarr.Series) Verdict {
	tvdbID, season, ok := tvdbTarget(m, entries)
	if !ok {
		return Verdict{Reason: "no TVDB mapping"}
	}
	v := Verdict{TVDBID: tvdbID}
	s, found := series[tvdbID]
	if !found {
		v.Reason = "not in Sonarr"
		return v
	}
	if m.Status != "FINISHED" {
		v.Reason = "still airing"
		return v
	}
	members := chain(m, byID, entries, tvdbID)
	stats, normal := s.Season(season)
	if !normal || season == 0 {
		// Sonarr keeps the whole anime in one season: count the whole chain.
		if len(s.Seasons) != 1 {
			v.Reason = "season cannot be matched"
			return v
		}
		stats = s.Seasons[0]
	} else {
		// Only the chain parts mapped to this very season count.
		kept := []anilist.Media{m}
		for _, p := range members[1:] {
			if e, mapped := entries[p.ID]; mapped && e.TVDBID == tvdbID && e.TVDBSeason == season {
				kept = append(kept, p)
			}
		}
		members = kept
	}
	v.SonarrSeason = stats.Number
	for _, p := range members {
		if p.Episodes <= 0 {
			v.Reason = "episode count unknown"
			v.Expected = 0
			return v
		}
		v.Expected += p.Episodes
	}
	v.Have, v.Total = stats.FileCount, stats.TotalCount
	switch {
	case v.Total < v.Expected:
		v.Reason = fmt.Sprintf("Sonarr knows %d of %d episodes", v.Total, v.Expected)
	case v.Have < v.Total || v.Total == 0:
		v.Reason = fmt.Sprintf("%d/%d episodes", v.Have, v.Total)
	default:
		v.Complete, v.Reason = true, "complete"
	}
	return v
}
