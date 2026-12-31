package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Maomao63/silo-plugin-anime-season-manager/anilist"
	"github.com/Maomao63/silo-plugin-anime-season-manager/mapping"
	"github.com/Maomao63/silo-plugin-anime-season-manager/silo"
	"github.com/Maomao63/silo-plugin-anime-season-manager/sonarr"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/httproute"
)

// A request normally goes to Silo, which passes it on to the right server. Two
// gaps in a TMDB entry break that for a series:
//
//   - No TheTVDB number: Sonarr cannot add it. The number is looked up in
//     Sonarr and sent along.
//   - Not filed as animation: Silo does not take it for anime and picks the
//     wrong Sonarr. If the administrator allows it, the plugin adds the series
//     to its own Sonarr instead.
//
// Both need a certain match; in doubt nothing is sent and the page says why.

// sonarrAddConfig is the "sonarr_add" settings entry.
type sonarrAddConfig struct {
	enabled bool
	profile string // quality profile; empty: the only one
	folder  string // root folder; empty: the only one
	search  bool
}

// refusal is a reason not to send a request, shown on the page.
type refusal struct {
	status  int
	message string
	detail  string // another program's own words, not translated
	arrURL  string
}

func (r *refusal) Error() string { return r.message + " " + r.detail }

func refuse(status int, message string) *refusal { return &refusal{status: status, message: message} }

func (r *refusal) response() *pluginv1.HandleHTTPResponse {
	out := map[string]string{"error": r.message}
	if r.detail != "" {
		out["detail"] = r.detail
	}
	if r.arrURL != "" {
		out["arr_url"], out["arr_name"] = r.arrURL, "Sonarr"
	}
	return jsonResponse(r.status, out)
}

func unclearMatch() *refusal {
	return refuse(http.StatusConflict, "No certain match on TheTVDB was found, so nothing was requested. Please add the title in Sonarr by hand.")
}

func sonarrDown() *refusal {
	return refuse(http.StatusBadGateway, "Sonarr cannot be reached, so nothing was requested. Please try again later.")
}

func jsonResponse(status int, v any) *pluginv1.HandleHTTPResponse {
	raw, _ := json.Marshal(v)
	return &pluginv1.HandleHTTPResponse{StatusCode: int32(status), Headers: jsonHeaders(), Body: raw}
}

type requestBody struct {
	MediaType  string  `json:"media_type"`
	TMDBID     int     `json:"tmdb_id"`
	AniListID  int     `json:"anilist_id"`
	Title      string  `json:"title"`
	Year       int     `json:"year"`
	PosterPath string  `json:"poster_path"`
	Seasons    []int64 `json:"seasons"`
}

func (s *server) handleRequest(ctx context.Context, viewer httproute.Viewer, req *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	// The page sends JSON; a cross-site form cannot set this content type
	// without a CORS preflight, which the host does not answer for us.
	if !strings.HasPrefix(strings.ToLower(httproute.Header(req, "Content-Type")), "application/json") {
		return jsonError(http.StatusUnsupportedMediaType, "JSON expected."), nil
	}
	profileID, reason := s.actingProfile(ctx, viewer)
	if profileID == "" {
		return jsonError(http.StatusForbidden, reason), nil
	}
	var body requestBody
	if err := json.Unmarshal(req.GetBody(), &body); err != nil {
		return jsonError(http.StatusBadRequest, "Invalid request."), nil
	}
	body.Title = strings.TrimSpace(body.Title)
	if !validMediaType(body.MediaType) || body.TMDBID <= 0 || body.Title == "" || len(body.Title) > 300 || len(body.Seasons) > 200 {
		return jsonError(http.StatusBadRequest, "Invalid request."), nil
	}
	for _, season := range body.Seasons {
		if season < 1 || season > 500 {
			return jsonError(http.StatusBadRequest, "Invalid season."), nil
		}
	}
	if body.MediaType == "movie" {
		body.Seasons = nil
	}
	// Silo forwards a request to Seerr/Sonarr/Radarr before it answers,
	// which can take longer than the host gives a plugin route (10 s). The
	// request must not be cut off halfway, so it runs on its own context; if
	// it is still running, the page asks for its outcome.
	run := s.outcomes.begin(stateKey(profileID, body.MediaType, body.TMDBID), s.now())
	if run == nil {
		return jsonError(http.StatusConflict, "This title is already being requested."), nil
	}
	client := s.client()
	go func() {
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		run.finish(s.fileRequest(bg, client, profileID, body))
	}()
	select {
	case <-run.done:
		return run.resp, nil
	case <-time.After(s.requestWait):
		return stillRunning(), nil
	}
}

func stillRunning() *pluginv1.HandleHTTPResponse {
	return jsonResponse(http.StatusAccepted, map[string]string{"state": "running", "message": "Request sent, Silo is still processing it."})
}

// handleRequestResult tells how a request ended that outlived its answer.
func (s *server) handleRequestResult(ctx context.Context, viewer httproute.Viewer, q *structpb.Struct) (*pluginv1.HandleHTTPResponse, error) {
	profileID, reason := s.actingProfile(ctx, viewer)
	if profileID == "" {
		return jsonError(http.StatusForbidden, reason), nil
	}
	tmdbID, _ := strconv.Atoi(queryString(q, "tmdb_id"))
	run := s.outcomes.get(stateKey(profileID, queryString(q, "media_type"), tmdbID))
	if run == nil {
		return jsonError(http.StatusNotFound, "Not found."), nil
	}
	select {
	case <-run.done:
		return run.resp, nil
	default:
		return stillRunning(), nil
	}
}

// fileRequest sends one request the right way and returns the page's answer.
func (s *server) fileRequest(ctx context.Context, c *silo.Client, profileID string, body requestBody) *pluginv1.HandleHTTPResponse {
	create := silo.CreateRequest{
		MediaType:  body.MediaType,
		TMDBID:     body.TMDBID,
		Title:      body.Title,
		Year:       body.Year,
		PosterPath: body.PosterPath,
		Seasons:    body.Seasons,
	}
	if body.MediaType == "series" {
		added, err := s.closeGaps(ctx, c, profileID, body, &create)
		var no *refusal
		switch {
		case errors.As(err, &no):
			slog.Warn("anime-season: not requested", "tmdb_id", body.TMDBID, "reason", no)
			return no.response()
		case err != nil:
			return siloError(err)
		case added != nil:
			return added
		}
	}
	raw, err := c.Create(ctx, profileID, create)
	if err != nil {
		slog.Warn("anime-season: request failed", "media_type", create.MediaType, "tmdb_id", create.TMDBID, "error", err)
		return siloError(err)
	}
	s.res.forgetState(profileID, create.MediaType, create.TMDBID)
	// Silo answers 201 for a request that is stored, even if passing it on to
	// Sonarr or Radarr has already failed for good.
	var made struct {
		State     string `json:"state"`
		Outcome   string `json:"outcome"`
		IsAnime   *bool  `json:"is_anime"`
		LastError string `json:"last_error"`
	}
	_ = json.Unmarshal(raw, &made)
	if made.State == "failed" || made.Outcome == "failed" {
		no := refuse(http.StatusBadGateway, "Silo accepted the request but could not pass it on, so nothing will be downloaded.")
		no.detail = made.LastError
		slog.Warn("anime-season: request failed after it was accepted", "media_type", create.MediaType, "tmdb_id", create.TMDBID, "error", made.LastError)
		return no.response()
	}
	slog.Info("anime-season: requested", "media_type", create.MediaType, "tmdb_id", create.TMDBID, "seasons", create.Seasons, "tvdb_id", create.TVDBID)
	out := map[string]string{"state": firstNonEmpty(made.State, "pending")}
	if create.MediaType == "series" && made.IsAnime != nil && !*made.IsAnime {
		out["warning"] = "Silo did not recognise this title as anime and may have sent it to another Sonarr. Please check."
	}
	return jsonResponse(http.StatusCreated, out)
}

func (s *server) addSettings() (sonarrAddConfig, *sonarr.Client) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.sonarrAdd, s.finish.sonarr
}

// closeGaps checks what Silo knows about a series. It adds a missing TheTVDB
// number to the request, or adds the series to Sonarr itself and returns the
// page's answer. Without either the request goes to Silo as it is.
func (s *server) closeGaps(ctx context.Context, c *silo.Client, profileID string, body requestBody, create *silo.CreateRequest) (*pluginv1.HandleHTTPResponse, error) {
	cfg, sc := s.addSettings()
	if !sc.Configured() {
		return nil, nil
	}
	st, err := s.titleState(ctx, c, profileID, body.MediaType, body.TMDBID)
	if err != nil {
		if cfg.enabled {
			return nil, err
		}
		return nil, nil // Silo decides alone, as without this check
	}
	anime := isAnimation(st.genres)
	if anime && st.tvdbID > 0 || !anime && !cfg.enabled {
		return nil, nil
	}
	if !anime && !st.requestable {
		return nil, notRequestable(st.reason)
	}
	it := s.seasonItem(ctx, body.AniListID)
	if it == nil {
		return nil, unclearMatch()
	}
	sr, season, err := s.matchSeries(ctx, sc, it, body.TMDBID, st)
	if err != nil {
		return nil, err
	}
	if anime {
		create.TVDBID = sr.TVDBID
		return nil, nil
	}

	library, err := sc.Series(ctx)
	if err != nil {
		return nil, sonarrDown()
	}
	seasons, known := pickSeasons(it, sr, season, st, body.Seasons)
	if have, ok := library[sr.TVDBID]; ok {
		return nil, alreadyThere(sc, have, seasons)
	}
	if !known {
		return nil, unclearMatch()
	}
	return s.addToSonarr(ctx, sc, cfg, sr, seasons, profileID, body)
}

// notRequestable turns Silo's reason into a message.
func notRequestable(reason string) *refusal {
	switch reason {
	case "already_requested":
		return refuse(http.StatusConflict, "Already requested.")
	case "quota_exceeded", "limit_reached":
		return refuse(http.StatusConflict, "Request limit reached.")
	case "blocked", "not_allowed":
		return refuse(http.StatusForbidden, "This profile may not make requests.")
	}
	return refuse(http.StatusConflict, "Silo does not allow a request for this title right now.")
}

func alreadyThere(sc *sonarr.Client, have sonarr.Series, seasons []int) *refusal {
	monitored := have.Monitored
	for _, n := range seasons {
		sn, ok := have.Season(n)
		monitored = monitored && ok && sn.Monitored
	}
	no := refuse(http.StatusConflict, "This title is already in Sonarr. Nothing was changed.")
	if !monitored {
		no = refuse(http.StatusConflict, "This title is in Sonarr, but it is not monitored there. Nothing was changed.")
	}
	no.arrURL = sc.PageURL(have)
	return no
}

// seasonItem finds the AniList anime the request came from on the page's two
// seasons, with everything known about it.
func (s *server) seasonItem(ctx context.Context, aniListID int) *Item {
	if aniListID <= 0 {
		return nil
	}
	entries, err := s.mapping.Entries(ctx)
	if err != nil {
		entries = map[int]mapping.Entry{}
	}
	current := anilist.SeasonOf(s.now())
	for _, season := range []anilist.Season{current, current.Next()} {
		media, err := s.anilist.Season(ctx, season)
		if err != nil {
			slog.Warn("anime-season: anilist", "season", season, "error", err)
		}
		for _, m := range media {
			if m.ID != aniListID {
				continue
			}
			it := buildItem(m, entries)
			if it.Year == 0 {
				it.Year = season.Year
			}
			s.loadMatches(ctx)
			s.applyMatches([]*Item{&it}, s.arrLists(ctx))
			return &it
		}
	}
	return nil
}

// matchSeries finds the anime on TheTVDB through Sonarr, and which season it
// is there (0: unknown). Only a certain match counts, and it must also be the
// TMDB title that was picked.
func (s *server) matchSeries(ctx context.Context, sc *sonarr.Client, it *Item, tmdbID int, st titleState) (sonarr.Series, int, error) {
	var sr sonarr.Series
	season, byID := 0, false
	ids := []int{st.tvdbID}
	if st.tvdbID == 0 {
		ids = []int{it.tvdbID}
	}
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		hit, err := sc.LookupID(ctx, id)
		if errors.Is(err, sonarr.ErrUnknown) {
			continue // the mapping list also names IDs that no longer exist
		}
		if err != nil {
			return sr, 0, sonarrDown()
		}
		sr, byID = hit, true
		if id == it.tvdbID && !it.tvdbGuess {
			season = it.tvdbSeason
		}
	}
	if !byID {
		m := &savedMatch{MediaType: "series"}
		if _, err := s.arrLookup(ctx, it, m); err != nil {
			return sr, 0, sonarrDown()
		}
		if m.TVDBID == 0 {
			return sr, 0, unclearMatch()
		}
		hit, err := sc.LookupID(ctx, m.TVDBID)
		if errors.Is(err, sonarr.ErrUnknown) {
			return sr, 0, unclearMatch()
		}
		if err != nil {
			return sr, 0, sonarrDown()
		}
		sr = hit
	}
	if season == 0 && grade(it, seriesCandidate(sr)) > 0 {
		season = 1 // the title's own start is what matched
	}

	picked := candidate{titles: []string{st.title, st.originalTitle}, date: st.date, year: st.year, genres: st.genres}
	switch t := it.Target; {
	case sr.TMDBID > 0:
		if sr.TMDBID != tmdbID {
			return sr, 0, unclearMatch()
		}
	case st.tvdbID == sr.TVDBID:
	case t != nil && t.TMDBID == tmdbID && (byID || !t.Guessed):
	case grade(it, picked) > 0:
	default:
		return sr, 0, unclearMatch()
	}
	return sr, season, nil
}

// pickSeasons translates the picked TMDB seasons into TheTVDB's. The two sites
// may count differently, so it is only certain for the anime's own season, or
// when both list the same season numbers.
func pickSeasons(it *Item, sr sonarr.Series, own int, st titleState, picked []int64) ([]int, bool) {
	var out []int
	t := it.Target
	switch {
	case own > 0 && len(picked) == 0,
		own > 0 && len(picked) == 1 && (len(st.seasons) == 1 || t != nil && !t.Guessed && t.Season == int(picked[0])):
		out = []int{own}
	case len(picked) == 0 && len(sr.Seasons) == 1:
		out = []int{sr.Seasons[0].Number}
	case len(picked) > 0 && len(sr.Seasons) == len(st.seasons):
		for _, sn := range sr.Seasons {
			if _, ok := st.seasons[sn.Number]; !ok {
				return nil, false
			}
		}
		for _, n := range picked {
			out = append(out, int(n))
		}
	default:
		return nil, false
	}
	for _, n := range out {
		if _, ok := sr.Season(n); !ok {
			return nil, false
		}
	}
	return out, true
}

func (s *server) addToSonarr(ctx context.Context, sc *sonarr.Client, cfg sonarrAddConfig, sr sonarr.Series, seasons []int, profileID string, body requestBody) (*pluginv1.HandleHTTPResponse, error) {
	profiles, err := sc.QualityProfiles(ctx)
	if err != nil {
		return nil, sonarrDown()
	}
	folders, err := sc.RootFolders(ctx)
	if err != nil {
		return nil, sonarrDown()
	}
	profile, ok := choose(profiles, func(p sonarr.Profile) bool { return strings.EqualFold(p.Name, cfg.profile) }, cfg.profile == "")
	if !ok {
		return nil, refuse(http.StatusConflict, "The quality profile for new series is missing or does not exist in Sonarr. An admin has to correct it in the plugin settings.")
	}
	folder, ok := choose(folders, func(f string) bool { return strings.TrimRight(f, "/") == strings.TrimRight(cfg.folder, "/") }, cfg.folder == "")
	if !ok {
		return nil, refuse(http.StatusConflict, "The root folder for new series is missing or does not exist in Sonarr. An admin has to correct it in the plugin settings.")
	}
	err = sc.Add(ctx, sr.TVDBID, sonarr.AddOptions{QualityProfileID: profile.ID, RootFolder: folder, Seasons: seasons, Search: cfg.search})
	s.res.series.reset()
	s.res.forgetState(profileID, body.MediaType, body.TMDBID)
	var addErr *sonarr.AddError
	switch {
	case errors.Is(err, sonarr.ErrExists):
		no := refuse(http.StatusConflict, "This title is already in Sonarr. Nothing was changed.")
		no.arrURL = sc.PageURL(sr)
		return nil, no
	case errors.As(err, &addErr):
		no := refuse(http.StatusBadGateway, "Sonarr did not add the title.")
		no.detail = addErr.Reason
		return nil, no
	case err != nil:
		slog.Warn("anime-season: sonarr add", "tvdb_id", sr.TVDBID, "error", err)
		return nil, refuse(http.StatusBadGateway, "Sonarr did not confirm the title. Please check there before you try again.")
	}
	slog.Info("anime-season: added to sonarr", "tvdb_id", sr.TVDBID, "tmdb_id", body.TMDBID, "seasons", seasons, "search", cfg.search)
	return jsonResponse(http.StatusCreated, map[string]string{
		"state": "in_sonarr", "message": "Added to Sonarr directly, because Silo would not have recognised it as anime:",
		"arr_url": sc.PageURL(sr), "arr_name": "Sonarr",
	}), nil
}

// choose returns the entry that fits, or with onlyOne the single one there is.
func choose[T any](list []T, fits func(T) bool, onlyOne bool) (T, bool) {
	var none T
	if onlyOne {
		if len(list) == 1 {
			return list[0], true
		}
		return none, false
	}
	for _, e := range list {
		if fits(e) {
			return e, true
		}
	}
	return none, false
}

// ---------- outcomes ----------

const outcomeTTL = 10 * time.Minute

// requestRun is one request; resp is set before done is closed.
type requestRun struct {
	began time.Time
	done  chan struct{}
	resp  *pluginv1.HandleHTTPResponse
}

func (r *requestRun) finish(resp *pluginv1.HandleHTTPResponse) {
	r.resp = resp
	close(r.done)
}

func (r *requestRun) finished() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// requestRuns keeps recent requests by state key. The zero value is ready.
type requestRuns struct {
	mu   sync.Mutex
	runs map[string]*requestRun
}

// begin starts a run, or returns nil while the same request is still going.
func (o *requestRuns) begin(key string, now time.Time) *requestRun {
	o.mu.Lock()
	defer o.mu.Unlock()
	for k, r := range o.runs {
		if r.finished() && now.Sub(r.began) > outcomeTTL {
			delete(o.runs, k)
		}
	}
	if r := o.runs[key]; r != nil && !r.finished() {
		return nil
	}
	if o.runs == nil {
		o.runs = map[string]*requestRun{}
	}
	r := &requestRun{began: now, done: make(chan struct{})}
	o.runs[key] = r
	return r
}

func (o *requestRuns) get(key string) *requestRun {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.runs[key]
}
