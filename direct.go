package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Maomao63/silo-plugin-anime-season-manager/silo"
	"github.com/Maomao63/silo-plugin-anime-season-manager/sonarr"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/httproute"
)

// With "Add series to Sonarr directly" on, series never go through Silo: the
// page picks a TheTVDB series and season through Sonarr, and the plugin adds
// it or switches the season on. TMDB, which counts seasons and episodes
// differently and lists new anime later, is not involved. Films stay with Silo.

// directItem reports a title that is requested through Sonarr in this mode.
func directItem(it *Item) bool {
	return it.Format != "MOVIE" && it.Format != "MUSIC" && (it.Target == nil || it.Target.MediaType == "series")
}

// directMode returns the settings and Sonarr when the mode is on.
func (s *server) directMode() (sonarrAddConfig, *sonarr.Client, bool) {
	cfg, sc := s.addSettings()
	return cfg, sc, cfg.enabled && sc.Configured()
}

// ---------- state on the page ----------

// applyDirect replaces what Silo and TMDB say about a series with Sonarr's
// state of the anime's season.
func applyDirect(items []*Item, series map[int]sonarr.Series, proofs map[int]sonarrProof) {
	for _, it := range items {
		if !directItem(it) {
			continue
		}
		lookup := it.Lookup
		it.Direct = true
		it.Requested, it.Lookup, it.RequestFailed, it.RequestError, it.Files, it.Total = "", "", false, "", 0, 0
		sr, season, ok := inSonarr(it, series)
		if !ok {
			if it.tvdbID == 0 && it.Target == nil {
				it.Lookup = lookup
			} else if it.special() {
				it.Lookup = "special"
			}
			continue
		}
		if it.special() && it.tvdbID == sr.TVDBID {
			p, asked := proofs[it.AniListID]
			applySpecial(it, sr, p, asked)
			continue
		}
		if own := ownSeason(it, sr); own > 0 {
			season = own
		}
		if it.seasonOpen() && it.tvdbID == sr.TVDBID && ownSeason(it, sr) == 0 {
			p, asked := proofs[it.AniListID]
			season = p.season
			if p.guess && !missingSeason(sr, it.tvdbSeason) {
				season = it.tvdbSeason
			}
			if !asked && it.sonarrID > 0 {
				// Its season may be monitored already: do not offer it yet.
				it.Lookup = "searching"
			} else if season == 0 && missingSeason(sr, it.tvdbSeason) {
				it.Lookup = "unlisted"
			}
		} else if missingSeason(sr, season) {
			it.Lookup = "unlisted"
		}
		if season == 0 && !it.sequel && len(sr.Seasons) == 1 {
			season = sr.Seasons[0].Number
		}
		st, ok := sr.Season(season)
		if !ok {
			if it.Lookup != "searching" && takesUnknown(it, sr) {
				if it.Lookup == "unlisted" {
					it.Total = it.Episodes
				}
				it.Requested, it.Lookup = "in_sonarr", ""
			}
			continue
		}
		it.Files, it.Total = st.FileCount, st.TotalCount
		// Before a season has ended, more episodes may still be listed. A
		// sequel may share its season, and the count, with an earlier cour.
		ended := it.Status == "FINISHED" ||
			it.Status != "NOT_YET_RELEASED" && !it.sequel && it.Episodes > 0 && st.TotalCount >= it.Episodes
		switch {
		case ended && st.TotalCount > 0 && st.FileCount >= st.TotalCount:
			it.Requested = "available"
		case sr.Monitored && st.Monitored:
			it.Requested = "in_sonarr"
			if it.Status != "FINISHED" {
				it.Total = max(it.Total, it.Episodes) // TheTVDB often lists only the first ones
			}
		}
	}
}

// takesNew: Sonarr will monitor the title's season by itself once TheTVDB lists
// it. Other formats end up among the specials, which Sonarr leaves off. A later
// part may be added to the latest season instead, which must then be on.
func takesNew(it *Item, sr sonarr.Series) bool {
	if !sr.NewSeasons || !seriesFormats[it.Format] {
		return false
	}
	if !rePart.MatchString(strings.Join(it.allTitles(), "\n")) {
		return true
	}
	latest := sonarr.SeasonStats{Monitored: true}
	for _, sn := range sr.Seasons {
		if sn.Number > latest.Number {
			latest = sn
		}
	}
	return latest.Monitored
}

// takesUnknown: Sonarr takes care of the title although its season is not
// found, as it is not listed yet (the number is then known) or all are on.
func takesUnknown(it *Item, sr sonarr.Series) bool {
	n := ownSeason(it, sr)
	if n == 0 && it.tvdbID == sr.TVDBID {
		n = it.tvdbSeason
	}
	return takesNew(it, sr) && (missingSeason(sr, n) || allMonitored(sr))
}

// couldTake: Sonarr would, if only it monitored new seasons of the series.
func couldTake(it *Item, sr sonarr.Series) bool {
	if sr.NewSeasons || !sr.Monitored {
		return false
	}
	sr.NewSeasons = true
	return takesUnknown(it, sr)
}

func allMonitored(sr sonarr.Series) bool {
	for _, sn := range sr.Seasons {
		if !sn.Monitored {
			return false
		}
	}
	return true
}

// missingSeason reports a season TheTVDB does not list yet.
func missingSeason(sr sonarr.Series, n int) bool {
	_, ok := sr.Season(n)
	return n > 0 && !ok
}

func (s *server) markDirect(items []*Item, series map[int]sonarr.Series) {
	if _, _, on := s.directMode(); !on {
		return
	}
	s.res.mu.Lock()
	defer s.res.mu.Unlock()
	applyDirect(items, series, s.res.proofs)
}

// ---------- finding the series ----------

// findSeries finds the anime's series on TheTVDB. Only a certain match counts;
// without one ok is false and the user picks from Sonarr's search.
func (s *server) findSeries(ctx context.Context, sc *sonarr.Client, it *Item, library map[int]sonarr.Series) (sr sonarr.Series, ok bool, err error) {
	byID := func(id int) (sonarr.Series, bool, error) {
		if id <= 0 {
			return sonarr.Series{}, false, nil
		}
		if have, ok := library[id]; ok {
			return have, true, nil
		}
		hit, err := sc.LookupID(ctx, id)
		if errors.Is(err, sonarr.ErrUnknown) {
			return hit, false, nil // the mapping list also names IDs that no longer exist
		}
		return hit, err == nil, err
	}
	byTitle := func(it *Item) (sonarr.Series, bool, error) {
		m := &savedMatch{MediaType: "series"}
		if _, err := s.arrLookup(ctx, it, m); err != nil {
			return sonarr.Series{}, false, err
		}
		return byID(m.TVDBID)
	}
	if sr, ok, err = byID(it.tvdbID); ok || err != nil {
		return sr, ok, err
	}
	if sr, _, ok = inSonarr(it, library); ok {
		return sr, true, nil
	}
	if sr, ok, err = byTitle(it); ok || err != nil || !it.sequel {
		return sr, ok, err
	}
	// A sequel belongs to the series of its first season.
	start := *it
	start.Target = nil // seriesRoots skips titles that have one
	root := s.seriesRoots(ctx, []Item{start})[it.AniListID]
	if root == nil {
		return sr, false, nil
	}
	if sr, ok, err = byID(root.tvdbID); ok || err != nil {
		return sr, ok, err
	}
	return byTitle(root)
}

// seasonOf tells which season of the series the anime is, 0 when unknown.
// guessed: only counted on from the season before.
func (s *server) seasonOf(ctx context.Context, sc *sonarr.Client, it *Item, sr sonarr.Series) (season int, guessed bool) {
	if n := ownSeason(it, sr); n > 0 {
		if _, ok := sr.Season(n); ok {
			return n, false
		}
		return 0, false
	}
	if sr.ID > 0 {
		episodes, err := sc.Episodes(ctx, sr.ID)
		if err != nil {
			slog.Warn("anime-season: sonarr episodes", "title", it.Title, "error", err)
		}
		p := proveEpisode(it, episodes)
		if p.season > 0 {
			return p.season, false
		}
		if err == nil && !p.guess {
			return 0, false
		}
	}
	if it.tvdbGuess && it.tvdbID == sr.TVDBID {
		if _, ok := sr.Season(it.tvdbSeason); ok {
			return it.tvdbSeason, true
		}
	}
	return 0, false
}

// ownSeason is the anime's season on TheTVDB as far as it is certain, else 0.
func ownSeason(it *Item, sr sonarr.Series) int {
	if it.tvdbID == sr.TVDBID && !it.tvdbGuess && it.tvdbSeason > 0 {
		return it.tvdbSeason
	}
	if grade(it, seriesCandidate(sr)) > 0 {
		return 1 // the title's own start is what matched
	}
	return 0
}

// ---------- routes ----------

type seriesView struct {
	TVDBID    int    `json:"tvdb_id"`
	Title     string `json:"title"`
	Year      int    `json:"year,omitempty"`
	Overview  string `json:"overview,omitempty"`
	InSonarr  bool   `json:"in_sonarr"`
	Monitored bool   `json:"monitored"`
	ArrURL    string `json:"arr_url,omitempty"`
}

type seasonView struct {
	Number    int  `json:"number"`
	Files     int  `json:"files"`
	Total     int  `json:"total"`
	Monitored bool `json:"monitored"`
}

// specialView is a special's part of season 0. Total is 0 when Sonarr does not
// tell which episodes it is.
type specialView struct {
	From   int  `json:"from"`
	Files  int  `json:"files"`
	Total  int  `json:"total"`
	Wanted bool `json:"wanted"`
	// Waiting: the rest is not listed yet, so there is nothing to switch on.
	Waiting bool `json:"waiting"`
}

func (s *server) viewSpecial(ctx context.Context, sc *sonarr.Client, it *Item, sr sonarr.Series) *specialView {
	if sr.ID == 0 {
		return &specialView{}
	}
	episodes, err := sc.Episodes(ctx, sr.ID)
	if err != nil {
		slog.Warn("anime-season: sonarr episodes", "title", it.Title, "error", err)
	}
	st := specialEpisodes(it, episodes)
	if st.from == 0 {
		return &specialView{}
	}
	return &specialView{From: st.from, Files: st.files, Total: it.Episodes,
		Wanted: sr.Monitored && st.wanted, Waiting: st.missing == 0 && st.files < it.Episodes}
}

func viewSeries(sc *sonarr.Client, sr sonarr.Series, in bool) seriesView {
	v := seriesView{TVDBID: sr.TVDBID, Title: sr.Title, Year: sr.Year, Overview: sr.Overview, InSonarr: in}
	if in {
		v.Monitored, v.ArrURL = sr.Monitored, sc.PageURL(sr)
	}
	return v
}

// directAccess checks the mode and the viewer for the routes below.
func (s *server) directAccess(ctx context.Context, viewer httproute.Viewer) (string, sonarrAddConfig, *sonarr.Client, *pluginv1.HandleHTTPResponse) {
	profileID, reason := s.actingProfile(ctx, viewer)
	if profileID == "" {
		return "", sonarrAddConfig{}, nil, jsonError(http.StatusForbidden, reason)
	}
	cfg, sc, on := s.directMode()
	if !on || !s.pageEnabled() {
		return "", cfg, nil, jsonError(http.StatusConflict, "Adding series to Sonarr is switched off in the plugin settings.")
	}
	return profileID, cfg, sc, nil
}

// routeTime leaves room below the 10 s after which the host cuts a route off.
const routeTime = 8 * time.Second

func sonarrAway(err error) *pluginv1.HandleHTTPResponse {
	slog.Warn("anime-season: sonarr", "error", err)
	return jsonError(http.StatusBadGateway, "Sonarr cannot be reached right now.")
}

// handleSeries describes the series and seasons for the request dialog: the
// one that was picked by hand, or the certain match. No match is no series.
func (s *server) handleSeries(ctx context.Context, viewer httproute.Viewer, q *structpb.Struct) (*pluginv1.HandleHTTPResponse, error) {
	_, _, sc, no := s.directAccess(ctx, viewer)
	if no != nil {
		return no, nil
	}
	ctx, cancel := context.WithTimeout(ctx, routeTime)
	defer cancel()
	aniListID, _ := strconv.Atoi(queryString(q, "anilist_id"))
	it := s.seasonItem(ctx, aniListID)
	if it == nil || !directItem(it) {
		return jsonError(http.StatusNotFound, "This title is no longer on the page. Please reload it."), nil
	}
	library, err := sc.Series(ctx)
	if err != nil {
		return sonarrAway(err), nil
	}
	s.res.series.expire() // the card must not fall behind what the dialog shows
	var sr sonarr.Series
	ok := false
	if picked, _ := strconv.Atoi(queryString(q, "tvdb_id")); picked > 0 {
		if sr, ok = library[picked]; !ok {
			sr, err = sc.LookupID(ctx, picked)
			ok = err == nil
			if errors.Is(err, sonarr.ErrUnknown) {
				err = nil
			}
		}
	} else {
		if sr, ok, err = s.findSeries(ctx, sc, it, library); err != nil {
			// The library was just read, so the search by hand can still work.
			slog.Warn("anime-season: automatic match", "title", it.Title, "error", err)
			ok, err = false, nil
		}
	}
	if err != nil {
		return sonarrAway(err), nil
	}
	out := struct {
		Series  *seriesView  `json:"series"`
		Seasons []seasonView `json:"seasons"`
		Season  int          `json:"season"`
		Guessed bool         `json:"guessed"`
		// Missing: TheTVDB does not seem to list the title's season yet.
		Missing bool `json:"missing"`
		// Taken: Sonarr takes care of it all the same. CanTake: it would, if it
		// monitored new seasons of the series.
		Taken   bool `json:"taken"`
		CanTake bool `json:"can_take"`
		// Special: the title is not a season but some of the specials.
		Special *specialView `json:"special,omitempty"`
	}{Seasons: []seasonView{}}
	if !ok {
		return jsonOK(out)
	}
	_, in := library[sr.TVDBID]
	if !in {
		sr.ID = 0
	}
	v := viewSeries(sc, sr, in)
	out.Series = &v
	if it.specialID == sr.TVDBID {
		out.Special = s.viewSpecial(ctx, sc, it, sr)
		return jsonOK(out)
	}
	out.Season, out.Guessed = s.seasonOf(ctx, sc, it, sr)
	out.Missing = out.Season == 0 && (it.sequel || missingSeason(sr, ownSeason(it, sr)))
	out.Taken = in && out.Missing && takesUnknown(it, sr)
	out.CanTake = in && out.Missing && couldTake(it, sr)
	for _, sn := range sr.Seasons {
		sv := seasonView{Number: sn.Number}
		if in {
			// A lookup names no episodes and marks every season as monitored.
			sv.Files, sv.Total, sv.Monitored = sn.FileCount, sn.TotalCount, sr.Monitored && sn.Monitored
		}
		out.Seasons = append(out.Seasons, sv)
	}
	return jsonOK(out)
}

// handleSeriesSearch passes Sonarr's search on, for picking by hand.
func (s *server) handleSeriesSearch(ctx context.Context, viewer httproute.Viewer, q *structpb.Struct) (*pluginv1.HandleHTTPResponse, error) {
	_, _, sc, no := s.directAccess(ctx, viewer)
	if no != nil {
		return no, nil
	}
	query := queryString(q, "q")
	if query == "" || len(query) > 200 {
		return jsonError(http.StatusBadRequest, "Invalid search."), nil
	}
	ctx, cancel := context.WithTimeout(ctx, routeTime)
	defer cancel()
	list, err := sc.Lookup(ctx, query)
	if err != nil {
		return sonarrAway(err), nil
	}
	results := []seriesView{}
	for _, sr := range list[:min(len(list), 12)] {
		results = append(results, viewSeries(sc, sr, sr.ID > 0))
	}
	return jsonOK(map[string]any{"results": results})
}

type seriesRequest struct {
	AniListID int   `json:"anilist_id"`
	TVDBID    int   `json:"tvdb_id"`
	Seasons   []int `json:"seasons"`
	// Link only stores which series and season the title is; season 0 leads a
	// special back to its own series.
	Link bool `json:"link"`
	// NewSeasons, without seasons, lets Sonarr monitor the seasons of a series
	// it has that TheTVDB does not list yet.
	NewSeasons bool `json:"new_seasons"`
}

// directKind stands for the media type in the key of a direct request's run.
const directKind = "tvdb"

func (s *server) handleSeriesRequest(ctx context.Context, viewer httproute.Viewer, req *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	// As for requests: no cross-site form can send this content type.
	if !strings.HasPrefix(strings.ToLower(httproute.Header(req, "Content-Type")), "application/json") {
		return jsonError(http.StatusUnsupportedMediaType, "JSON expected."), nil
	}
	profileID, cfg, sc, no := s.directAccess(ctx, viewer)
	if no != nil {
		return no, nil
	}
	var body seriesRequest
	if err := json.Unmarshal(req.GetBody(), &body); err != nil || body.TVDBID <= 0 || len(body.Seasons) > 200 {
		return jsonError(http.StatusBadRequest, "Invalid request."), nil
	}
	if (len(body.Seasons) == 0) != body.NewSeasons || body.Link && len(body.Seasons) != 1 {
		return jsonError(http.StatusBadRequest, "Please pick at least one season."), nil
	}
	for _, n := range body.Seasons {
		if n < 0 || n == 0 && !body.Link {
			return jsonError(http.StatusBadRequest, "Invalid season."), nil
		}
	}
	return s.runRequest(ctx, stateKey(profileID, directKind, body.TVDBID), func(ctx context.Context) *pluginv1.HandleHTTPResponse {
		resp, err := s.requestSeries(ctx, sc, cfg, body)
		var no *refusal
		if errors.As(err, &no) {
			slog.Warn("anime-season: not requested", "tvdb_id", body.TVDBID, "reason", no)
			return no.response()
		}
		return resp
	}), nil
}

// requestSeries adds the series, or switches the picked seasons of one Sonarr
// has on. Everything else in Sonarr stays as it is.
func (s *server) requestSeries(ctx context.Context, sc *sonarr.Client, cfg sonarrAddConfig, body seriesRequest) (*pluginv1.HandleHTTPResponse, error) {
	it := s.seasonItem(ctx, body.AniListID)
	if it == nil || !directItem(it) {
		return nil, refuse(http.StatusNotFound, "This title is no longer on the page. Please reload it.")
	}
	resp, err := s.requestFor(ctx, sc, cfg, it, body)
	if err == nil {
		s.settleQueued(ctx, body)
	}
	return resp, err
}

func (s *server) requestFor(ctx context.Context, sc *sonarr.Client, cfg sonarrAddConfig, it *Item, body seriesRequest) (*pluginv1.HandleHTTPResponse, error) {
	if it.specialID == body.TVDBID {
		if body.Link && body.Seasons[0] == 0 {
			if !it.special() {
				s.storePick(ctx, it, 0, 0) // back from a wrong series
			}
			return jsonResponse(http.StatusOK, map[string]string{"state": "linked", "message": "Match saved:"}), nil
		}
		return nil, refuse(http.StatusConflict, "This is a special, which Sonarr keeps outside the regular seasons. Please switch it on in Sonarr by hand.")
	}
	// Sonarr takes a series back as a whole, so two changes must not overlap.
	s.arrWrite.Lock()
	defer s.arrWrite.Unlock()
	library, err := sc.Series(ctx)
	if err != nil {
		return nil, sonarrDown()
	}
	s.res.series.expire()
	sr, have := library[body.TVDBID]
	if !have {
		sr, err = sc.LookupID(ctx, body.TVDBID)
		if errors.Is(err, sonarr.ErrUnknown) {
			return nil, refuse(http.StatusNotFound, "TheTVDB does not list this series any more.")
		}
		if err != nil {
			return nil, sonarrDown()
		}
	}
	var off []sonarr.SeasonStats
	for _, n := range body.Seasons {
		sn, ok := sr.Season(n)
		if !ok {
			return nil, refuse(http.StatusConflict, "TheTVDB does not list this season yet, so nothing was requested.")
		}
		if !have || !sr.Monitored || !sn.Monitored {
			off = append(off, sn)
		}
	}
	if body.Link {
		s.storePick(ctx, it, body.TVDBID, body.Seasons[0])
		return jsonResponse(http.StatusOK, map[string]string{"state": "linked", "message": "Match saved:"}), nil
	}
	if body.NewSeasons && (!have || !couldTake(it, sr)) || !body.NewSeasons && len(off) == 0 {
		no := refuse(http.StatusConflict, "This is already monitored in Sonarr. Nothing was changed.")
		no.arrURL = sc.PageURL(sr)
		return nil, no
	}
	defer s.res.series.reset()

	out := map[string]string{"state": "in_sonarr", "arr_url": sc.PageURL(sr), "arr_name": "Sonarr"}
	if !have {
		if err := s.addToSonarr(ctx, sc, cfg, sr, body.Seasons); err != nil {
			return nil, err
		}
		out["message"] = "Added to Sonarr:"
	} else {
		err := s.quietEpisodes(ctx, sc, sr, body.Seasons)
		if err == nil {
			err = sc.MonitorSeasons(ctx, sr.ID, body.Seasons)
		}
		if err != nil {
			slog.Warn("anime-season: monitor seasons", "tvdb_id", sr.TVDBID, "error", err)
			return nil, refuse(http.StatusBadGateway, "Sonarr did not confirm the change. Please check there before you try again.")
		}
		out["message"] = "Season switched on in Sonarr:"
		if body.NewSeasons {
			out["message"] = "New seasons are now monitored in Sonarr:"
		}
		for _, sn := range off {
			if !cfg.search || sn.TotalCount > 0 && sn.FileCount >= sn.TotalCount {
				continue
			}
			if err := sc.SearchSeason(ctx, sr.ID, sn.Number); err != nil {
				slog.Warn("anime-season: search season", "tvdb_id", sr.TVDBID, "season", sn.Number, "error", err)
				out["warning"] = "The season is monitored, but Sonarr did not start the search. Please start it there."
			}
		}
		slog.Info("anime-season: seasons switched on in sonarr", "tvdb_id", sr.TVDBID, "seasons", body.Seasons, "search", cfg.search)
	}
	s.rememberPick(ctx, sc, it, sr, body.Seasons)
	return jsonResponse(http.StatusCreated, out), nil
}

// addToSonarr adds a series Sonarr does not have.
func (s *server) addToSonarr(ctx context.Context, sc *sonarr.Client, cfg sonarrAddConfig, sr sonarr.Series, seasons []int) error {
	cfg, err := s.withTarget(ctx, cfg)
	if err != nil {
		return settingsUnreadable(err)
	}
	profiles, folders, err := sonarrChoices(ctx, sc)
	if err != nil {
		return sonarrDown()
	}
	profile, okProfile := pickProfile(profiles, cfg.profile)
	folder, okFolder := pickFolder(folders, cfg.folder)
	if !okProfile || !okFolder {
		return refuse(http.StatusConflict, "No valid quality profile or root folder is chosen for new series. An admin can pick them on this page under Sonarr options.")
	}
	err = sc.Add(ctx, sr.TVDBID, sonarr.AddOptions{QualityProfileID: profile.ID, RootFolder: folder, Seasons: seasons, Search: cfg.search})
	var addErr *sonarr.AddError
	switch {
	case err == nil:
		slog.Info("anime-season: added to sonarr", "tvdb_id", sr.TVDBID, "seasons", seasons, "search", cfg.search)
		return nil
	case errors.As(err, &addErr):
		no := refuse(http.StatusBadGateway, "Sonarr did not add the title.")
		no.detail = addErr.Reason
		return no
	}
	slog.Warn("anime-season: sonarr add", "tvdb_id", sr.TVDBID, "error", err)
	return refuse(http.StatusBadGateway, "Sonarr did not confirm the title. Please check there before you try again.")
}

// quietEpisodes prepares a switched-off series: episodes monitored one by one in
// its other seasons did nothing so far and must not wake up with it.
func (s *server) quietEpisodes(ctx context.Context, sc *sonarr.Client, sr sonarr.Series, picked []int) error {
	if sr.Monitored {
		return nil
	}
	episodes, err := sc.Episodes(ctx, sr.ID)
	if err != nil {
		return err
	}
	var ids []int
	for _, e := range episodes {
		if e.Monitored && !slices.Contains(picked, e.Season) {
			ids = append(ids, e.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return sc.UnmonitorEpisodes(ctx, ids)
}

// rememberPick keeps the series the user requested for a title, so that the page
// shows its state although no automatic match is certain. The requested seasons
// say which one the title is only if that is not known better: one may also
// request an earlier season to catch up.
func (s *server) rememberPick(ctx context.Context, sc *sonarr.Client, it *Item, sr sonarr.Series, picked []int) {
	same := it.tvdbID == sr.TVDBID
	season, guessed := s.seasonOf(ctx, sc, it, sr)
	if guessed && !slices.Contains(picked, season) {
		return
	}
	// Season 1 of a sequel's own series is most likely an earlier part.
	if season == 0 && len(picked) == 1 && !(same && it.sequel && picked[0] == 1) {
		season = picked[0]
	}
	if same && (season == 0 || !it.tvdbGuess && it.tvdbSeason > 0) {
		return
	}
	s.storePick(ctx, it, sr.TVDBID, season)
}

func (s *server) storePick(ctx context.Context, it *Item, tvdbID, season int) {
	r := &s.res
	r.mu.Lock()
	if r.matches == nil {
		r.matches = map[int]savedMatch{}
	}
	m := r.matches[it.AniListID]
	if m.MediaType == "" {
		m.MediaType = "series"
	}
	m.PickedTVDB, m.PickedSeason, m.Found = tvdbID, season, s.now()
	r.matches[it.AniListID] = m
	delete(r.proofs, it.AniListID) // read from the series matched before
	gen := r.gen
	r.mu.Unlock()
	s.saveMatches(ctx, gen)
}

// keepPick carries a pick by hand over to a newer automatic match.
func keepPick(next, old savedMatch) savedMatch {
	next.PickedTVDB, next.PickedSeason = old.PickedTVDB, old.PickedSeason
	return next
}

// closeGaps adds the TheTVDB number to a request through Silo when TMDB lacks
// it, as Sonarr cannot add a series without it.
func (s *server) closeGaps(ctx context.Context, c *silo.Client, profileID string, body requestBody, create *silo.CreateRequest) error {
	_, sc := s.addSettings()
	if !sc.Configured() {
		return nil
	}
	st, err := s.titleState(ctx, c, profileID, body.MediaType, body.TMDBID)
	// A title Silo will not take for anime goes to another Sonarr; a number
	// would only make sure that it ends up there.
	if err != nil || st.tvdbID > 0 || !isAnimation(st.genres) {
		return nil
	}
	it := s.seasonItem(ctx, body.AniListID)
	if it == nil {
		return unclearMatch()
	}
	sr, err := s.matchTMDB(ctx, sc, it, body.TMDBID, st)
	if err != nil {
		return err
	}
	create.TVDBID = sr.TVDBID
	return nil
}

// matchTMDB finds the series on TheTVDB that is certainly the picked TMDB
// title.
func (s *server) matchTMDB(ctx context.Context, sc *sonarr.Client, it *Item, tmdbID int, st titleState) (sonarr.Series, error) {
	sr, err := sonarr.Series{}, sonarr.ErrUnknown
	if it.tvdbID > 0 {
		sr, err = sc.LookupID(ctx, it.tvdbID)
	}
	byID := err == nil
	if errors.Is(err, sonarr.ErrUnknown) {
		m := &savedMatch{MediaType: "series"}
		if _, err = s.arrLookup(ctx, it, m); err == nil {
			if m.TVDBID == 0 {
				return sr, unclearMatch()
			}
			sr, err = sc.LookupID(ctx, m.TVDBID)
		}
	}
	if errors.Is(err, sonarr.ErrUnknown) {
		return sr, unclearMatch()
	}
	if err != nil {
		return sr, sonarrDown()
	}
	picked := candidate{titles: []string{st.title, st.originalTitle}, date: st.date, year: st.year, genres: st.genres}
	t := it.Target
	if sr.TMDBID == tmdbID || sr.TMDBID == 0 &&
		(t != nil && t.TMDBID == tmdbID && (byID || !t.Guessed) || grade(it, picked) > 0) {
		return sr, nil
	}
	return sr, unclearMatch()
}
