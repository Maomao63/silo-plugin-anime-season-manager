package main

import (
	"context"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Maomao63/silo-plugin-anime-season-manager/sonarr"
)

// AniList calls every continuation a sequel: a new season, the second half of
// the running one, a special or a spin-off. "Season of the prequel + 1" is
// therefore only a guess. This file replaces it with proof from the dates on
// which seasons and episodes start.

// rePart marks the later part of a season that already exists.
var rePart = regexp.MustCompile(`(?i)\b(part|cour)\s*\.?\s*([2-9]|ii+|two)\b|第\s*[2-9２-９]\s*クール|後半|後編`)

type seasonProof int

const (
	seasonUnknown seasonProof = iota // nothing speaks for or against the guess
	seasonProven
	seasonMissing // TMDB has no such season
)

// proveSeason finds the TMDB season of a sequel in the series' season list.
func proveSeason(it *Item, guess int, st titleState) (int, seasonProof) {
	hit, nearest := 0, 8
	for n, sn := range st.seasons {
		if d, ok := daysApart(it.Start, sn.airDate); ok && d < nearest {
			hit, nearest = n, d
		}
	}
	if hit > 0 {
		return hit, seasonProven
	}
	if rePart.MatchString(strings.Join(it.allTitles(), "\n")) {
		// The latest season that began before, at most two years ago (One Punch Man: 15 months).
		latest := ""
		for n, sn := range st.seasons {
			d, ok := daysApart(it.Start, sn.airDate)
			if ok && sn.airDate < it.Start && d <= 730 && sn.airDate > latest {
				hit, latest = n, sn.airDate
			}
		}
		if hit > 0 {
			return hit, seasonProven
		}
	}
	if guess <= 0 {
		return 0, seasonUnknown
	}
	sn, ok := st.seasons[guess]
	if !ok {
		return 0, seasonMissing
	}
	// A merged season began long ago, with its first part.
	merged := it.Target != nil && it.Target.merged
	if d, dated := daysApart(it.Start, sn.airDate); !merged && dated && d > 100 {
		return 0, seasonMissing // that number is another season
	}
	return guess, seasonUnknown
}

// sonarrProof is what Sonarr's episode list says about a sequel: the episode
// that airs on the sequel's start day.
type sonarrProof struct {
	until     time.Time
	mark      string // of the series when the episodes were read
	season    int    // 0: no such episode
	monitored bool
	hasFile   bool
	guess     bool         // without such an episode: the guessed season may well be it
	special   specialState // only for a special
}

func proveEpisode(it *Item, episodes []sonarr.Episode) sonarrProof {
	var p sonarrProof
	nearest := sameStartDays + 1
	for _, e := range episodes {
		if d, ok := daysApart(it.Start, e.AirDate); ok && e.Season > 0 && d < nearest {
			nearest = d
			p.season, p.monitored, p.hasFile = e.Season, e.Monitored, e.HasFile
		}
	}
	p.guess = p.season == 0 && guessFits(it, episodes)
	return p
}

// guessFits: nothing speaks against the guessed season. Long before the start
// AniList often knows only the month, and TheTVDB lists episodes without a date.
// A season that began long before or after the title is another one, and an OVA
// is none at all.
func guessFits(it *Item, episodes []sonarr.Episode) bool {
	if !it.tvdbGuess || it.tvdbSeason <= 0 || !seriesFormats[it.Format] {
		return false
	}
	first := ""
	for _, e := range episodes {
		if e.Season == it.tvdbSeason && e.AirDate != "" && (first == "" || e.AirDate < first) {
			first = e.AirDate
		}
	}
	if first == "" {
		return true
	}
	start, late := it.Start, 100
	if start == "" && it.Year > 0 {
		start = strconv.Itoa(it.Year)
	}
	switch len(start) {
	case len("2027"):
		start, late = start+"-01-01", late+365
	case len("2027-04"):
		start, late = start+"-01", late+30
	}
	d, ok := daysApart(start, first)
	return ok && (first < start && d <= 100 || first >= start && d <= late)
}

// seasonOpen: the series on TheTVDB is known, but not for certain its season.
func (it *Item) seasonOpen() bool {
	return it.tvdbID > 0 && (it.tvdbGuess || it.tvdbSeason == 0)
}

// proofDue: the episodes of the title's series are to be read, for the first
// time or because Sonarr changed something. The caller holds r.mu.
func (r *resolver) proofDue(now time.Time, it *Item) bool {
	p := r.proofs[it.AniListID]
	return it.seasonOpen() && it.sonarrID > 0 && (!now.Before(p.until) || p.mark != it.sonarrMark)
}

// loadSonarrProof reads the episodes of a sequel's series when Sonarr has it.
func (s *server) loadSonarrProof(ctx context.Context, gen int, it *Item) {
	if !it.seasonOpen() {
		return
	}
	arr := s.arrLists(ctx)
	sr, ok := arr.series[it.tvdbID]
	if !ok {
		return
	}
	s.mu.RLock()
	sc := s.finish.sonarr
	s.mu.RUnlock()
	episodes, err := sc.Episodes(ctx, sr.ID)
	p := proveEpisode(it, episodes)
	if it.special() {
		p.special = specialEpisodes(it, episodes)
	}
	p.mark, p.until = sr.Mark, s.now().Add(stateTTL)
	if it.Direct && it.special() {
		p.until = s.now().Add(specialTTL)
	}
	if err != nil {
		slog.Warn("anime-season: sonarr episodes", "title", it.Title, "error", err)
		p.until, p.guess = s.now().Add(errorTTL), false
	}
	r := &s.res
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gen != gen {
		return
	}
	if r.proofs == nil {
		r.proofs = map[int]sonarrProof{}
	}
	r.proofs[it.AniListID] = p
}

// applySonarrLists applies Sonarr's list together with the episode proofs.
func (s *server) applySonarrLists(items []*Item, series map[int]sonarr.Series) {
	s.res.mu.Lock()
	defer s.res.mu.Unlock()
	for _, it := range items {
		if it.seasonOpen() {
			it.sonarrID, it.sonarrMark = series[it.tvdbID].ID, series[it.tvdbID].Mark
		}
	}
	applySonarr(items, series, s.res.proofs)
}
