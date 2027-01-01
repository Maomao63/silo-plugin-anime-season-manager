package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/Maomao63/silo-plugin-anime-season-manager/radarr"
	"github.com/Maomao63/silo-plugin-anime-season-manager/silo"
	"github.com/Maomao63/silo-plugin-anime-season-manager/sonarr"
)

// The mapping list often knows a new anime only weeks after AniList does.
// This file closes that gap: the lists of Sonarr and Radarr name the TMDB title
// of what is already there, Silo's search finds the rest, and Silo's detail
// document tells per season what is requested, by whichever profile.

const (
	matchStateKey = "matches"
	matchTTL      = 30 * 24 * time.Hour // found titles
	missTTL       = 12 * time.Hour      // searched, nothing certain found
	stateTTL      = 10 * time.Minute
	errorTTL      = 5 * time.Minute  // pause after a failed lookup
	mineTTL       = 30 * time.Second // the profile's requests in Silo
	specialTTL    = time.Minute      // a switch of an episode that has not aired shows in no list
	arrTTL        = 10 * time.Second // Sonarr and Radarr lists; the open page asks every 15 s
	arrErrorTTL   = time.Minute      // when one does not answer
	arrReadLimit  = 30 * time.Second // for reading one of them
	arrWait       = 5 * time.Second  // the page waits that long for the first one
	resolveBudget = 5 * time.Minute
	resolveJobs   = 3 // parallel lookups
)

// savedMatch is a title found by search, kept in the host's instance state.
type savedMatch struct {
	MediaType string `json:"media_type"`
	TMDBID    int    `json:"tmdb_id"` // 0: only TheTVDB lists it so far
	TVDBID    int    `json:"tvdb_id,omitempty"`
	Season    int    `json:"season,omitempty"`
	// Parent: the series this sequel belongs to, found through its first
	// season; which season the sequel is stays open.
	Parent bool `json:"parent,omitempty"`
	// PickedTVDB and PickedSeason are what the user requested by hand; they
	// count more than any automatic match. PickedSeason 0: several.
	PickedTVDB   int       `json:"picked_tvdb,omitempty"`
	PickedSeason int       `json:"picked_season,omitempty"`
	Found        time.Time `json:"found"`
}

// titleState is what Silo's detail document says about one TMDB title.
type titleState struct {
	until     time.Time
	request   string // state of the active request, any profile's
	available bool
	seasons   map[int]seasonState

	tvdbID        int
	title         string
	originalTitle string
	date          string // YYYY-MM-DD or empty
	year          int
	genres        []string
}

// miss is a search without a certain hit.
type miss struct {
	retry  time.Time
	lookup string // unlisted, unclear, or empty after an error
}

type seasonState struct {
	requested, available bool
	airDate              string
}

// resolver holds the lookup caches. The zero value is ready to use.
type resolver struct {
	mu      sync.Mutex
	gen     int // raised by reset, so an old run cannot fill new caches
	loaded  bool
	matches map[int]savedMatch    // AniList ID
	misses  map[string]miss       // profile|AniList ID
	proofs  map[int]sonarrProof   // AniList ID
	states  map[string]titleState // profile|type:TMDB ID
	running chan struct{}         // closed when the current run ends

	series arrCache[sonarr.Series]
	movies arrCache[radarr.Movie]

	mine      map[string]ownRequests // profile
	mineStamp int                    // raised by every request, so an older answer is not kept
}

// ownRequests are the requests of a profile in Silo.
type ownRequests struct {
	list  []silo.Request
	until time.Time
}

// myRequests keeps the profile's requests for a moment: Silo hands them out in
// pages, and every open page asks again and again.
func (s *server) myRequests(ctx context.Context, profileID string) ([]silo.Request, error) {
	r := &s.res
	r.mu.Lock()
	known, stamp := r.mine[profileID], r.mineStamp
	r.mu.Unlock()
	if s.now().Before(known.until) {
		return known.list, nil
	}
	list, err := s.client().MyRequests(ctx, profileID)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.mineStamp == stamp {
		if r.mine == nil {
			r.mine = map[string]ownRequests{}
		}
		r.mine[profileID] = ownRequests{list: list, until: s.now().Add(mineTTL)}
	}
	return list, nil
}

// forgetMine makes the next page read the requests again.
func (r *resolver) forgetMine() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mine = nil
	r.mineStamp++
}

// reset drops everything that depends on the settings.
func (r *resolver) reset() {
	r.mu.Lock()
	r.gen++
	r.misses, r.states, r.proofs, r.running = nil, nil, nil, nil
	r.mu.Unlock()
	r.series.reset()
	r.movies.reset()
	r.forgetMine()
}

func stateKey(profileID, mediaType string, tmdbID int) string {
	return profileID + "|" + requestKey(mediaType, tmdbID)
}

func missKey(profileID string, aniListID int) string {
	return profileID + "|" + strconv.Itoa(aniListID)
}

func (r *resolver) forgetState(profileID, mediaType string, tmdbID int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.states, stateKey(profileID, mediaType, tmdbID))
}

// ---------- Sonarr and Radarr ----------

// arrCache keeps the title list of Sonarr or Radarr for a short time. A large
// library takes Sonarr a second or more, so the page gets the last list at
// once while a new one is read in the background.
type arrCache[T any] struct {
	mu      sync.Mutex
	list    map[int]T
	until   time.Time
	changed bool          // the list is known to be out of date: wait for a new one
	stamp   int           // raised by reset and expire, so a read that began before does not count
	running chan struct{} // closed when the current read ends
}

func (c *arrCache[T]) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.list, c.until, c.running = nil, time.Time{}, nil
	c.stamp++
}

// expire makes the next get wait for a new list; without an answer the old one
// stays.
func (c *arrCache[T]) expire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.until, c.changed, c.running = time.Time{}, true, nil
	c.stamp++
}

// get returns the list, or the last known one when the service does not
// answer. updating: a newer one is on its way.
func (c *arrCache[T]) get(ctx context.Context, now func() time.Time, name string, load func(context.Context) (map[int]T, error)) (list map[int]T, updating bool) {
	limit := time.After(arrWait)
	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		if now().Before(c.until) {
			return c.list, false
		}
		c.read(ctx, now, name, load)
		running, stamp := c.running, c.stamp
		if c.list != nil && !c.changed {
			return c.list, true
		}
		c.mu.Unlock()
		over := false
		select {
		case <-running:
		case <-limit:
			over = true
		case <-ctx.Done():
			over = true
		}
		c.mu.Lock()
		// Discarded by a change meanwhile: this read does not count, so read again.
		if over || c.stamp == stamp {
			return c.list, c.running != nil || c.stamp != stamp
		}
	}
}

// read starts reading the list unless that is going on. The caller holds c.mu.
func (c *arrCache[T]) read(ctx context.Context, now func() time.Time, name string, load func(context.Context) (map[int]T, error)) {
	if c.running == nil {
		done, stamp, began := make(chan struct{}), c.stamp, now()
		c.running = done
		go func() {
			defer close(done)
			bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), arrReadLimit)
			defer cancel()
			list, err := load(bg)
			if err != nil {
				slog.Warn("anime-season: "+name+" list", "error", err)
			}
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.stamp != stamp {
				return
			}
			c.running, c.changed = nil, false
			if err != nil {
				c.until = began.Add(arrErrorTTL)
				return
			}
			c.list, c.until = list, began.Add(arrTTL)
		}()
	}
}

// arrLists is what Sonarr and Radarr already have; a list is nil without
// that service's API key.
type arrLists struct {
	series map[int]sonarr.Series // TVDB ID
	movies map[int]radarr.Movie  // TMDB ID
	// updating: newer lists are on their way.
	updating bool
}

func (s *server) arrLists(ctx context.Context) arrLists {
	s.mu.RLock()
	sc, rc := s.finish.sonarr, s.radarr
	s.mu.RUnlock()
	var out arrLists
	var newSeries, newMovies bool
	var wg sync.WaitGroup
	if sc.Configured() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out.series, newSeries = s.res.series.get(ctx, s.now, "sonarr", sc.Series)
		}()
	}
	if rc.Configured() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out.movies, newMovies = s.res.movies.get(ctx, s.now, "radarr", rc.Movies)
		}()
	}
	wg.Wait()
	out.updating = newSeries || newMovies
	return out
}

// onlyInArr reports a state that a real Silo request state replaces.
func onlyInArr(state string) bool { return state == "in_sonarr" || state == "in_radarr" }

// sentOn reports a request that Silo has passed on and that is not done yet.
func sentOn(state string) bool {
	return state != "" && state != "pending" && !finished(state) && !onlyInArr(state)
}

// finished reports a request that is done.
func finished(state string) bool { return state == "available" || state == "completed" }

// findRadarr finds a film in Radarr: by TMDB ID, else by title and year.
func findRadarr(it *Item, movies map[int]radarr.Movie) (radarr.Movie, bool) {
	if t := it.Target; t != nil {
		m, ok := movies[t.TMDBID]
		return m, ok && t.MediaType == "movie"
	}
	if it.Format != "MOVIE" {
		return radarr.Movie{}, false
	}
	list := make([]radarr.Movie, 0, len(movies))
	for _, m := range movies {
		list = append(list, m)
	}
	i := best(it, list, movieCandidate)
	if i < 0 {
		return radarr.Movie{}, false
	}
	return list[i], true
}

// applyRadarr marks films Radarr monitors, and films it has for a request
// Silo has sent on, as long as Silo has no file.
func applyRadarr(items []*Item, movies map[int]radarr.Movie) {
	for _, it := range items {
		if finished(it.Requested) || it.InLibrary {
			continue
		}
		if m, ok := findRadarr(it, movies); ok && (m.Monitored || sentOn(it.Requested)) {
			it.Requested = "in_radarr"
		}
	}
}

// findSonarr finds the anime in Sonarr: by TVDB ID, else by its titles and
// start (the mapping list also names TVDB IDs that no longer exist). The
// season is 0 when unknown.
func findSonarr(it *Item, series map[int]sonarr.Series) (sonarr.Series, int, bool) {
	if it.Format == "MOVIE" || len(series) == 0 {
		return sonarr.Series{}, 0, false
	}
	if sr, ok := series[it.tvdbID]; ok && it.tvdbID > 0 {
		return sr, it.tvdbSeason, true
	}
	list := make([]sonarr.Series, 0, len(series))
	for _, sr := range series {
		list = append(list, sr)
	}
	i := best(it, list, seriesCandidate)
	if i < 0 {
		return sonarr.Series{}, 0, false
	}
	return list[i], 1, true
}

// inSonarr is findSonarr that also takes the series with the target's
// TMDB ID; the season is then unknown, as the two sites count differently.
func inSonarr(it *Item, series map[int]sonarr.Series) (sonarr.Series, int, bool) {
	if sr, season, ok := findSonarr(it, series); ok {
		return sr, season, true
	}
	if t := it.Target; t != nil && t.MediaType == "series" && t.TMDBID > 0 {
		for _, sr := range series {
			if sr.TMDBID == t.TMDBID {
				return sr, 0, true
			}
		}
	}
	return sonarr.Series{}, 0, false
}

// applySonarr marks the titles Sonarr takes care of. A request Silo has sent
// on is marked whenever Sonarr has the series: Sonarr may monitor only single
// episodes, or not list the season yet. Without such a request the series must
// be monitored, a sequel's season too, and Silo must have no files of it; or
// Sonarr takes the season by itself once it is listed.
func applySonarr(items []*Item, series map[int]sonarr.Series, proofs map[int]sonarrProof) {
	for _, it := range items {
		if finished(it.Requested) {
			continue
		}
		sr, season, ok := inSonarr(it, series)
		if ok && sentOn(it.Requested) {
			it.Requested = "in_sonarr"
			continue
		}
		requested := it.Requested != ""
		if p := proofs[it.AniListID]; it.tvdbGuess && p.season > 0 {
			if sr, ok := series[it.tvdbID]; ok && sr.Monitored && p.monitored && (requested || !p.hasFile) {
				it.Requested = "in_sonarr"
			}
			continue
		}
		if !ok || !sr.Monitored {
			continue
		}
		if season == 0 && len(sr.Seasons) == 1 {
			season = sr.Seasons[0].Number
		}
		if !requested && !it.InLibrary && season == 1 {
			it.Requested = "in_sonarr"
			continue
		}
		_, asked := proofs[it.AniListID]
		open := it.seasonOpen() && it.sonarrID > 0 && !asked // its episodes may tell another season
		if !requested && !open && !it.special() && missingSeason(sr, season) && takesNew(it, sr) {
			it.Requested = "in_sonarr"
			continue
		}
		st, ok := sr.Season(season)
		if !ok || !st.Monitored || !requested && it.InLibrary && (season <= 1 || st.FileCount > 0) {
			continue
		}
		it.Requested = "in_sonarr"
	}
}

// applyLinks adds the address of each title's page in Sonarr or Radarr,
// monitored or not.
func (s *server) applyLinks(items []*Item, arr arrLists) {
	s.mu.RLock()
	sc, rc := s.finish.sonarr, s.radarr
	s.mu.RUnlock()
	for _, it := range items {
		if m, ok := findRadarr(it, arr.movies); ok {
			it.ArrURL, it.ArrName = rc.PageURL(m), "Radarr"
		} else if sr, _, ok := inSonarr(it, arr.series); ok {
			if link := sc.PageURL(sr); link != "" {
				it.ArrURL, it.ArrName = link, "Sonarr"
			}
		}
	}
}

// ---------- applying what is known ----------

// applyMatches gives items without a target the one Sonarr, Radarr or an earlier
// search found.
func (s *server) applyMatches(items []*Item, arr arrLists) {
	_, _, direct := s.directMode()
	s.res.mu.Lock()
	defer s.res.mu.Unlock()
	for _, it := range items {
		saved, known := s.res.matches[it.AniListID]
		// Its own series on TheTVDB is better than a season counted on from the prequel.
		if known && saved.TVDBID > 0 && !saved.Parent && (it.tvdbID == 0 || it.tvdbGuess) {
			it.tvdbID, it.tvdbSeason, it.tvdbGuess = saved.TVDBID, 1, false
		}
		// A special is none of the series' seasons, whatever 0.10.1 let one pick.
		if saved.PickedTVDB > 0 && !(direct && it.special() && saved.PickedTVDB == it.tvdbID) {
			it.tvdbID, it.tvdbSeason, it.tvdbGuess = saved.PickedTVDB, saved.PickedSeason, false
		}
		if it.Target != nil {
			if it.Target.Guessed && known && !saved.Parent && saved.TMDBID > 0 && saved.PickedTVDB == 0 {
				// Listed under its own title: a spin-off, not a season.
				it.Target = &Target{MediaType: saved.MediaType, TMDBID: saved.TMDBID, Season: saved.Season, Source: "search"}
				if !direct || !it.special() {
					it.tvdbID, it.tvdbSeason, it.tvdbGuess = saved.TVDBID, saved.Season, false
				}
			}
			continue
		}
		// A TVDB season is not always the TMDB season: only season 1 is
		// taken over, anything else is left for the dialog.
		if sr, season, ok := findSonarr(it, arr.series); ok && sr.TMDBID > 0 {
			if season != 1 {
				season = 0
			}
			it.Target = &Target{MediaType: "series", TMDBID: sr.TMDBID, Season: season, Source: "sonarr"}
			continue
		}
		if m, ok := findRadarr(it, arr.movies); ok {
			it.Target = &Target{MediaType: "movie", TMDBID: m.TMDBID, Source: "radarr"}
			continue
		}
		if known && saved.TMDBID > 0 {
			it.Target = &Target{MediaType: saved.MediaType, TMDBID: saved.TMDBID, Season: saved.Season, Source: "search"}
			if saved.Parent {
				it.Target.Guessed, it.Target.Source = true, "prequel"
			}
		}
	}
}

// requestedFor is the request state of the target, or empty.
func (st titleState) requestedFor(t *Target) string {
	state := firstNonEmpty(st.request, "pending")
	if t.MediaType == "movie" || len(st.seasons) == 0 {
		return st.request
	}
	if t.Season > 0 {
		if st.seasons[t.Season].requested {
			return state
		}
		return ""
	}
	// Season unknown: only when nothing is left to request.
	any := false
	for _, sn := range st.seasons {
		if !sn.requested && !sn.available {
			return ""
		}
		any = any || sn.requested
	}
	if any {
		return state
	}
	return ""
}

func (s *server) applyStates(profileID string, items []*Item) {
	s.res.mu.Lock()
	defer s.res.mu.Unlock()
	for _, it := range items {
		it.Lookup = ""
		if it.Target == nil {
			if profileID != "" && searchable(it.Format) {
				it.Lookup = "searching"
				if ms, ok := s.res.misses[missKey(profileID, it.AniListID)]; ok {
					it.Lookup = ms.lookup
				}
			}
			continue
		}
		st, ok := s.res.states[stateKey(profileID, it.Target.MediaType, it.Target.TMDBID)]
		if !ok {
			continue
		}
		it.InLibrary = it.InLibrary || st.available
		if it.Target.Guessed && it.Target.MediaType == "series" && len(st.seasons) > 0 {
			switch n, proof := proveSeason(it, it.Target.Season, st); proof {
			case seasonProven:
				t := *it.Target
				t.Season, t.Guessed = n, false
				it.Target = &t
			case seasonMissing:
				it.noSeason = true
				it.Lookup = "searching"
				if ms, ok := s.res.misses[missKey(profileID, it.AniListID)]; ok {
					it.Lookup = "unlisted"
					if ms.lookup == "" {
						it.Lookup = "" // the search failed: say nothing
					}
				}
				if p := s.res.proofs[it.AniListID]; p.season > 0 {
					it.Lookup = "" // TheTVDB counts it to a known season
				}
			}
		}
		if req := st.requestedFor(it.Target); req != "" && (it.Requested == "" || onlyInArr(it.Requested)) {
			it.Requested = req
			it.Lookup = ""
		}
	}
}

// ---------- background lookup ----------

// searchable: a format AniList has not set yet may be a series or a film.
func searchable(format string) bool { return format != "MUSIC" }

// pendingJobs lists the items whose title or state is still to be looked up
// for the profile. The caller holds r.mu.
func (r *resolver) pendingJobs(now time.Time, profileID string, items []*Item) []Item {
	var jobs []Item
	queued := map[string]bool{}
	for _, it := range items {
		// Only its episodes tell the state of a special, so also when it is there.
		recheck := it.Direct && it.special() && r.proofDue(now, it)
		if it.Requested != "" && !onlyInArr(it.Requested) && !recheck {
			continue
		}
		if t := it.Target; t != nil {
			key := stateKey(profileID, t.MediaType, t.TMDBID)
			// "Serie da" is all the page shows for a first season.
			if t.Guessed && it.noSeason && !now.Before(r.misses[missKey(profileID, it.AniListID)].retry) {
				jobs = append(jobs, *it)
				queued[key] = true
				continue
			}
			if r.proofDue(now, it) {
				jobs = append(jobs, *it)
				queued[key] = true
				continue
			}
			if it.InLibrary && (t.MediaType == "movie" || t.Season == 1) || queued[key] || now.Before(r.states[key].until) {
				continue
			}
			queued[key] = true
		} else if r.proofDue(now, it) {
			// Sonarr's episodes tell the season, also without a TMDB title.
		} else if !searchable(it.Format) || now.Before(r.misses[missKey(profileID, it.AniListID)].retry) {
			continue
		}
		jobs = append(jobs, *it)
	}
	return jobs
}

func (s *server) resolvePending(profileID string, items []*Item) bool {
	s.res.mu.Lock()
	defer s.res.mu.Unlock()
	return len(s.res.pendingJobs(s.now(), profileID, items)) > 0
}

// startResolve looks up in the background what the items still lack. It
// returns nil when nothing is to do, else a channel closed at the end of the
// run. Only one run goes at a time; it may be another profile's.
func (s *server) startResolve(ctx context.Context, profileID string, items []*Item) <-chan struct{} {
	r := &s.res
	r.mu.Lock()
	defer r.mu.Unlock()
	jobs := r.pendingJobs(s.now(), profileID, items)
	if len(jobs) == 0 {
		return nil
	}
	if r.running != nil {
		return r.running
	}
	done := make(chan struct{})
	r.running = done
	gen, c := r.gen, s.client()
	go func() {
		defer close(done)
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), resolveBudget)
		defer cancel()
		roots := s.seriesRoots(bg, jobs)
		queue := make(chan Item)
		var wg sync.WaitGroup
		for range resolveJobs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for it := range queue {
					s.resolveOne(bg, c, gen, profileID, it, roots[it.AniListID])
				}
			}()
		}
	feed:
		for _, it := range jobs {
			select {
			case queue <- it:
			case <-bg.Done():
				break feed
			}
		}
		close(queue)
		wg.Wait()
		s.saveMatches(bg, gen)
		r.mu.Lock()
		if r.gen == gen {
			r.running = nil
		}
		r.mu.Unlock()
	}()
	return done
}

func (s *server) resolveOne(ctx context.Context, c *silo.Client, gen int, profileID string, it Item, root *Item) {
	if it.seasonOpen() {
		s.loadSonarrProof(ctx, gen, &it)
	}
	if it.Target != nil {
		s.res.mu.Lock()
		known := s.now().Before(s.res.states[stateKey(profileID, it.Target.MediaType, it.Target.TMDBID)].until)
		s.res.mu.Unlock()
		if known && it.Direct && it.special() {
			return // its episodes are read often, Silo need not be asked each time
		}
		st, err := s.titleState(ctx, c, profileID, it.Target.MediaType, it.Target.TMDBID)
		if err != nil {
			slog.Warn("anime-season: title state", "tmdb_id", it.Target.TMDBID, "error", err)
		}
		s.res.storeState(gen, stateKey(profileID, it.Target.MediaType, it.Target.TMDBID), st)
		if err != nil || !it.Target.Guessed || it.Target.MediaType != "series" || len(st.seasons) == 0 {
			return
		}
		if _, proof := proveSeason(&it, it.Target.Season, st); proof != seasonMissing {
			return
		}
		// No such season: it may be listed under its own title. The state is
		// refreshed far more often than that is worth asking.
		s.res.mu.Lock()
		wait := s.now().Before(s.res.misses[missKey(profileID, it.AniListID)].retry)
		s.res.mu.Unlock()
		if wait {
			return
		}
	}
	if it.Target == nil && it.seasonOpen() {
		// It was due for its episodes; the search has its own, longer pause.
		s.res.mu.Lock()
		wait := s.now().Before(s.res.misses[missKey(profileID, it.AniListID)].retry)
		s.res.mu.Unlock()
		if wait {
			return
		}
	}
	f, err := s.searchMatch(ctx, c, profileID, &it)
	if it.Target != nil && f.match != nil && f.match.TMDBID == it.Target.TMDBID && f.match.MediaType == it.Target.MediaType {
		f = found{lookup: "unlisted"} // only the series itself again
	}
	if err == nil && it.Target == nil && f.match == nil && it.sequel {
		f, err = s.parentMatch(ctx, c, profileID, root)
	}
	now := s.now()
	r := &s.res
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gen != gen {
		return
	}
	if err == nil && f.match != nil {
		if r.matches == nil {
			r.matches = map[int]savedMatch{}
		}
		r.matches[it.AniListID] = keepPick(*f.match, r.matches[it.AniListID])
	}
	key := missKey(profileID, it.AniListID)
	if err == nil && f.match != nil && f.match.TMDBID > 0 {
		delete(r.misses, key)
		r.putState(stateKey(profileID, f.match.MediaType, f.match.TMDBID), f.state)
		slog.Info("anime-season: matched by search", "title", it.Title, "media_type", f.match.MediaType,
			"tmdb_id", f.match.TMDBID, "tvdb_id", f.match.TVDBID, "parent", f.match.Parent)
		return
	}
	ms := miss{retry: now.Add(missTTL), lookup: f.lookup}
	if err != nil {
		ms.retry = now.Add(errorTTL)
		slog.Warn("anime-season: search match", "title", it.Title, "error", err)
	} else {
		tvdb := 0
		if f.match != nil {
			tvdb = f.match.TVDBID
		}
		slog.Info("anime-season: no certain match", "title", it.Title, "lookup", f.lookup, "tvdb_id", tvdb)
	}
	if r.misses == nil {
		r.misses = map[string]miss{}
	}
	r.misses[key] = ms
}

// seriesRoots walks from each sequel without a target back to the first
// season, or to the first prequel the mapping list knows, and returns that by
// the sequel's AniList ID. A sequel whose chain cannot be read is left out.
func (s *server) seriesRoots(ctx context.Context, jobs []Item) map[int]*Item {
	entries, err := s.mapping.Entries(ctx)
	if err != nil {
		return nil
	}
	known := map[int]*Item{}
	at := map[int]*Item{} // sequel -> how far its walk is
	for i := range jobs {
		if it := &jobs[i]; it.Target == nil && it.sequel && it.Format != "MOVIE" {
			at[it.AniListID] = it
		}
	}
	roots := map[int]*Item{}
	for step := 0; step < 12 && len(at) > 0; step++ {
		var need []int
		asked := map[int]bool{}
		for _, it := range at {
			for _, p := range it.prequels {
				if known[p] == nil && !asked[p] {
					asked[p] = true
					need = append(need, p)
				}
			}
		}
		if len(need) > 0 {
			media, err := s.anilist.Media(ctx, need)
			if err != nil {
				slog.Warn("anime-season: prequels", "error", err)
				return roots
			}
			for _, m := range media {
				it := buildItem(m, entries)
				known[m.ID] = &it
			}
		}
		for id, it := range at {
			var next *Item
			for _, p := range it.prequels {
				if k := known[p]; k != nil && k.Format != "MOVIE" && k.AniListID != id {
					next = k
					break
				}
			}
			switch {
			case next == nil:
				if it.AniListID != id {
					roots[id] = it
				}
				delete(at, id)
			case next.Target != nil && next.Target.MediaType == "series" || len(next.prequels) == 0:
				roots[id] = next
				delete(at, id)
			default:
				at[id] = next
			}
		}
	}
	return roots
}

// parentMatch finds the series a sequel belongs to through its first season.
func (s *server) parentMatch(ctx context.Context, c *silo.Client, profileID string, root *Item) (found, error) {
	if root == nil {
		return found{lookup: "unclear"}, nil
	}
	m := &savedMatch{MediaType: "series", Parent: true, Found: s.now()}
	if t := root.Target; t != nil && t.MediaType == "series" {
		st, err := s.titleState(ctx, c, profileID, t.MediaType, t.TMDBID)
		if notFound(err) {
			return found{lookup: "unclear"}, nil
		}
		m.TMDBID = t.TMDBID
		return found{match: m, state: st}, err
	}
	f, err := s.searchMatch(ctx, c, profileID, root)
	if err != nil || f.match == nil || f.match.TMDBID == 0 {
		return found{lookup: f.lookup}, err
	}
	m.TMDBID = f.match.TMDBID
	return found{match: m, state: f.state}, nil
}

func (r *resolver) storeState(gen int, key string, st titleState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gen == gen {
		r.putState(key, st)
	}
}

func (r *resolver) putState(key string, st titleState) {
	if r.states == nil {
		r.states = map[string]titleState{}
	}
	r.states[key] = st
}

// titleState reads Silo's detail document. After an
// error the state is empty and valid for a short pause.
func (s *server) titleState(ctx context.Context, c *silo.Client, profileID, mediaType string, tmdbID int) (st titleState, err error) {
	raw, err := c.Detail(ctx, profileID, mediaType, tmdbID)
	var doc struct {
		Availability  string   `json:"availability"`
		Genres        []string `json:"genres"`
		TVDBID        int      `json:"tvdb_id"`
		Title         string   `json:"title"`
		OriginalTitle string   `json:"original_title"`
		FirstAirDate  string   `json:"first_air_date"`
		ReleaseDate   string   `json:"release_date"`
		Year          int      `json:"year"`
		Request       struct {
			Status string `json:"status"`
			State  string `json:"state"`
		} `json:"request"`
		Seasons []struct {
			Number       int    `json:"season_number"`
			Availability string `json:"availability"`
			Requested    bool   `json:"requested"`
			AirDate      string `json:"air_date"`
		} `json:"seasons"`
	}
	if err == nil {
		err = json.Unmarshal(raw, &doc)
	}
	if err != nil {
		return titleState{until: s.now().Add(errorTTL)}, err
	}
	st = titleState{
		until:     s.now().Add(stateTTL),
		request:   firstNonEmpty(doc.Request.State, doc.Request.Status),
		available: doc.Availability == "available",
		seasons:   map[int]seasonState{},

		tvdbID:        doc.TVDBID,
		title:         doc.Title,
		originalTitle: doc.OriginalTitle,
		date:          firstNonEmpty(doc.FirstAirDate, doc.ReleaseDate),
		year:          doc.Year,
		genres:        doc.Genres,
	}
	for _, sn := range doc.Seasons {
		if sn.Number > 0 {
			st.seasons[sn.Number] = seasonState{requested: sn.Requested, available: sn.Availability == "available", airDate: sn.AirDate}
		}
	}
	return st, nil
}

type searchResult struct {
	MediaType   string `json:"media_type"`
	TMDBID      int    `json:"tmdb_id"`
	Title       string `json:"title"`
	Year        int    `json:"year"`
	ReleaseDate string `json:"release_date"`
}

// found is the outcome of searchMatch. Without a TMDB ID the match may still
// carry a TVDB ID, and lookup says how it stands with TMDB.
type found struct {
	match  *savedMatch
	state  titleState
	lookup string
}

// searchMatch looks the anime up under all its titles: first in TheTVDB or
// TMDB through Sonarr or Radarr, whose answers carry the IDs, then with Silo's
// own search. Only a certain hit counts (see best); a wrong one would request
// the wrong title, so in doubt the user keeps the search button.
func (s *server) searchMatch(ctx context.Context, c *silo.Client, profileID string, it *Item) (found, error) {
	switch it.Format {
	case "MOVIE":
		return s.searchKind(ctx, c, profileID, it, "movie")
	case "":
		f, err := s.searchKind(ctx, c, profileID, it, "movie")
		if err != nil || f.match != nil && f.match.TMDBID > 0 {
			return f, err
		}
		g, err := s.searchKind(ctx, c, profileID, it, "series")
		if f.lookup == "unclear" && g.lookup == "unlisted" {
			g.lookup = f.lookup
		}
		return g, err
	}
	return s.searchKind(ctx, c, profileID, it, "series")
}

func (s *server) searchKind(ctx context.Context, c *silo.Client, profileID string, it *Item, kind string) (found, error) {
	m := &savedMatch{MediaType: kind, Found: s.now()}
	if kind == "series" {
		m.Season = 1 // the title's own start is what matched
	}
	extra, arrErr := s.arrLookup(ctx, it, m)
	if m.TMDBID > 0 {
		st, err := s.titleState(ctx, c, profileID, kind, m.TMDBID)
		if err == nil {
			return found{match: m, state: st}, nil
		}
		if !notFound(err) {
			return found{}, err
		}
		m.TMDBID = 0
	}

	lookup := "unlisted"
	checked := map[int]bool{}
	for _, q := range it.queries(6, extra) {
		raw, err := c.Search(ctx, profileID, q, kind)
		if err != nil {
			return found{}, err
		}
		var page struct {
			Results []searchResult `json:"results"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return found{}, err
		}
		var results []searchResult
		for _, r := range page.Results {
			if r.TMDBID > 0 && r.MediaType == kind {
				results = append(results, r)
			}
		}
		hit := best(it, results, resultCandidate)
		// The certain hit first, then the top results, whose detail document
		// may prove them by TVDB ID or original title.
		order := make([]int, 0, 4)
		if hit >= 0 {
			order = append(order, hit)
		}
		for i := 0; i < len(results) && i < 3; i++ {
			if i != hit {
				order = append(order, i)
			}
		}
		for _, i := range order {
			r := results[i]
			if checked[r.TMDBID] || len(checked) >= 6 {
				continue
			}
			checked[r.TMDBID] = true
			st, err := s.titleState(ctx, c, profileID, kind, r.TMDBID)
			if notFound(err) {
				continue
			}
			if err != nil {
				return found{}, err
			}
			sameTVDB := m.TVDBID > 0 && st.tvdbID == m.TVDBID
			cand := resultCandidate(r)
			cand.titles = append(cand.titles, st.originalTitle)
			cand.genres = st.genres
			g := grade(it, cand)
			// Any other result needs proof its title alone did not give:
			// best saw it and did not choose it.
			proven := i == hit || g > grade(it, resultCandidate(r))
			drawn := isAnimation(st.genres) || len(st.genres) == 0 && g >= gradeDate
			if sameTVDB || g > 0 && proven && drawn {
				m.TMDBID = r.TMDBID
				return found{match: m, state: st}, nil
			}
			if related(it, cand) {
				lookup = "unclear"
			}
		}
	}
	out := found{lookup: lookup}
	if m.TVDBID > 0 {
		out.match = m
	}
	return out, arrErr
}

// arrLookup fills the match's IDs from Sonarr's or Radarr's lookup and
// returns the title found there as a further search text. An error only
// means the outcome is less certain; Silo's search still follows.
func (s *server) arrLookup(ctx context.Context, it *Item, m *savedMatch) (string, error) {
	s.mu.RLock()
	sc, rc := s.finish.sonarr, s.radarr
	s.mu.RUnlock()
	for _, q := range it.queries(4, "") {
		switch {
		case m.MediaType == "series" && sc.Configured():
			list, err := sc.Lookup(ctx, q)
			if err != nil {
				return "", err
			}
			if i := best(it, list, seriesCandidate); i >= 0 {
				m.TVDBID, m.TMDBID = list[i].TVDBID, list[i].TMDBID
				return list[i].Title, nil
			}
		case m.MediaType == "movie" && rc.Configured():
			list, err := rc.Lookup(ctx, q)
			if err != nil {
				return "", err
			}
			if i := best(it, list, movieCandidate); i >= 0 {
				m.TMDBID = list[i].TMDBID
				return list[i].Title, nil
			}
		default:
			return "", nil
		}
	}
	return "", nil
}

func notFound(err error) bool {
	var apiErr *silo.APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound
}

// ---------- persistence ----------

// loadMatches reads the saved matches once; expired ones are searched again.
func (s *server) loadMatches(ctx context.Context) {
	r := &s.res
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.loaded {
		st := s.state()
		if st == nil {
			return
		}
		raw, found, err := st.ReadInstanceState(ctx, matchStateKey)
		if err != nil {
			slog.Warn("anime-season: read matches", "error", err)
			return
		}
		r.loaded = true
		saved := map[int]savedMatch{}
		if found && len(raw) > 0 {
			if err := json.Unmarshal(raw, &saved); err != nil {
				slog.Warn("anime-season: unreadable matches, starting fresh", "error", err)
			}
		}
		for id, m := range r.matches {
			saved[id] = m
		}
		r.matches = saved
		r.misses = s.readMisses(ctx, st, r.misses)
	}
	for id, m := range r.matches {
		if m.PickedTVDB == 0 && s.now().Sub(m.Found) > matchTTL {
			delete(r.matches, id)
		}
	}
}

func (s *server) saveMatches(ctx context.Context, gen int) {
	st := s.state()
	r := &s.res
	r.mu.Lock()
	if st == nil || !r.loaded || r.gen != gen {
		r.mu.Unlock()
		return
	}
	raw, err := json.Marshal(r.matches)
	misses := savedMisses(r.misses, s.now())
	r.mu.Unlock()
	if err == nil {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		err = st.WriteInstanceState(sctx, matchStateKey, raw)
		if err == nil && misses != nil {
			err = st.WriteInstanceState(sctx, missStateKey, misses)
		}
	}
	if err != nil {
		slog.Warn("anime-season: save matches", "error", err)
	}
}
