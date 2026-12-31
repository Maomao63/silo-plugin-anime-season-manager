package main

import (
	"context"
	"log/slog"
	"slices"

	"github.com/Maomao63/silo-plugin-anime-season-manager/silo"
	"github.com/Maomao63/silo-plugin-anime-season-manager/sonarr"
)

// Silo's Sonarr plugin monitors only as many episodes as TMDB lists. When
// TheTVDB already lists more, it leaves the season itself off, and the later
// episodes would never be downloaded. This file switches such a season on
// right after its request.

type completion int

const (
	completeNothing completion = iota // nothing to do, or not certain
	completeDone
	completeFailed
)

// completeSeason switches the requested season on if Silo left it partly
// monitored. It only touches the anime's own, certain season.
func (s *server) completeSeason(ctx context.Context, c *silo.Client, profileID string, body requestBody) completion {
	cfg, sc := s.addSettings()
	if !cfg.enabled || !sc.Configured() {
		return completeNothing
	}
	st, err := s.titleState(ctx, c, profileID, body.MediaType, body.TMDBID)
	if err != nil {
		slog.Warn("anime-season: check season", "tmdb_id", body.TMDBID, "error", err)
		return completeNothing
	}
	s.res.series.reset() // Silo may just have added it
	library, err := sc.Series(ctx)
	if err != nil {
		slog.Warn("anime-season: check season", "tmdb_id", body.TMDBID, "error", err)
		return completeNothing
	}
	sr, ok := library[st.tvdbID]
	if !ok || st.tvdbID == 0 {
		ok = false
		for _, have := range library {
			if have.TMDBID == body.TMDBID {
				sr, ok = have, true
				break
			}
		}
	}
	it := s.seasonItem(ctx, body.AniListID)
	if !ok || !sr.Monitored || it == nil {
		return completeNothing
	}
	seasons, known := pickSeasons(it, sr, ownSeason(it, sr), st, body.Seasons)
	if !known {
		return completeNothing
	}
	episodes, err := sc.Episodes(ctx, sr.ID)
	if err != nil {
		slog.Warn("anime-season: check season", "tmdb_id", body.TMDBID, "error", err)
		return completeNothing
	}
	seasons = slices.DeleteFunc(seasons, func(n int) bool {
		sn, _ := sr.Season(n)
		// Without a single monitored episode Silo has not chosen this season.
		return sn.Monitored || !slices.ContainsFunc(episodes, func(e sonarr.Episode) bool { return e.Season == n && e.Monitored })
	})
	if len(seasons) == 0 {
		return completeNothing
	}
	if err := sc.MonitorSeasons(ctx, sr.ID, seasons); err != nil {
		slog.Warn("anime-season: monitor season", "tvdb_id", sr.TVDBID, "seasons", seasons, "error", err)
		return completeFailed
	}
	s.res.series.reset()
	slog.Info("anime-season: season switched on in sonarr", "tvdb_id", sr.TVDBID, "seasons", seasons)
	return completeDone
}

// ownSeason is the anime's season on TheTVDB, or 0 when unknown.
func ownSeason(it *Item, sr sonarr.Series) int {
	if it.tvdbID == sr.TVDBID && !it.tvdbGuess && it.tvdbSeason > 0 {
		return it.tvdbSeason
	}
	if grade(it, seriesCandidate(sr)) > 0 {
		return 1 // the title's own start is what matched
	}
	return 0
}
