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

// This file sends requests to Silo, which passes them on to the right server:
// films always, series unless they go to Sonarr directly (see direct.go).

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
	if _, _, direct := s.directMode(); direct && body.MediaType == "series" {
		return jsonError(http.StatusConflict, "Series are now requested through Sonarr. Please reload the page."), nil
	}
	client := s.client()
	return s.runRequest(ctx, stateKey(profileID, body.MediaType, body.TMDBID), func(ctx context.Context) *pluginv1.HandleHTTPResponse {
		return s.fileRequest(ctx, client, profileID, body)
	}), nil
}

// runRequest runs one request on its own context: passing it on can take longer
// than the host gives a plugin route (10 s), and it must not be cut off halfway.
// If it is still running, the page asks for its outcome.
func (s *server) runRequest(ctx context.Context, key string, do func(context.Context) *pluginv1.HandleHTTPResponse) *pluginv1.HandleHTTPResponse {
	run := s.outcomes.begin(key, s.now())
	if run == nil {
		return jsonError(http.StatusConflict, "This title is already being requested.")
	}
	go func() {
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		run.finish(do(bg))
	}()
	select {
	case <-run.done:
		return run.resp
	case <-time.After(s.requestWait):
		return stillRunning()
	}
}

func stillRunning() *pluginv1.HandleHTTPResponse {
	return jsonResponse(http.StatusAccepted, map[string]string{"state": "running", "message": "Request sent, it is still being processed."})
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
		var no *refusal
		if err := s.closeGaps(ctx, c, profileID, body, &create); errors.As(err, &no) {
			slog.Warn("anime-season: not requested", "tmdb_id", body.TMDBID, "reason", no)
			return no.response()
		}
	}
	raw, err := c.Create(ctx, profileID, create)
	s.res.forgetMine()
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
