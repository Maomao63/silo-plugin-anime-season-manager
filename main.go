// Command plugin adds an "Anime-Season" page to Silo's sidebar: the current
// and the next anime season from AniList, with poster, genres and title, and
// a button that requests a title through Silo's own request flow.
//
// The page opens as a plain page outside Silo's app, so it cannot use the
// viewer's Silo session. Requests go through this plugin instead, with an
// account API key the administrator enters in the plugin settings; the
// plugin acts as the viewer's profile and only for profiles of that account.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Maomao63/silo-plugin-anime-season-manager/anilist"
	"github.com/Maomao63/silo-plugin-anime-season-manager/mapping"
	"github.com/Maomao63/silo-plugin-anime-season-manager/radarr"
	"github.com/Maomao63/silo-plugin-anime-season-manager/silo"
	"github.com/Maomao63/silo-plugin-anime-season-manager/sonarr"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/httproute"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtime"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtimehost"
)

// version is set at build time via -ldflags "-X main.version=...".
var version string

//go:embed manifest.json
var manifestJSON []byte

//go:embed web/index.html
var indexHTML []byte

// presenceChecker is the part of the runtime host the plugin uses.
type presenceChecker interface {
	CheckMediaPresence(ctx context.Context, provider, mediaType string, ids []string) (map[string]runtimehost.MediaPresence, error)
}

type server struct {
	pluginv1.UnimplementedHttpRoutesServer

	anilist *anilist.Client
	mapping *mapping.Store
	now     func() time.Time
	host    func() presenceChecker
	// requestWait is how long a request answer may take before the page
	// is told "accepted"; below the host's 10 s route limit.
	requestWait time.Duration
	// resolveWait is how long the page waits for the background lookup of
	// unknown titles before it is answered with resolving: true.
	resolveWait time.Duration

	// state is the host's instance state (the Finish notebook).
	state func() stateStore

	mu                sync.RWMutex
	silo              *silo.Client
	seasonPageEnabled bool
	finish            finishConfig
	radarr            *radarr.Client
	finishMu          sync.Mutex

	res resolver

	profilesMu      sync.Mutex
	owner           silo.KeyOwner
	profiles        map[string]silo.Profile
	profilesFetched time.Time
}

func newServer() *server {
	ua := "silo-plugin-anime-season-manager"
	if version != "" {
		ua += "/" + version
	}
	return &server{
		anilist:     anilist.NewClient(ua),
		mapping:     mapping.NewStore(ua),
		now:         time.Now,
		requestWait: 7 * time.Second,
		resolveWait: 3 * time.Second,
		host: func() presenceChecker {
			if h := runtime.Host(); h != nil {
				return h
			}
			return nil
		},
		state: func() stateStore {
			if h := runtime.Host(); h != nil {
				return h
			}
			return nil
		},
		silo:              silo.NewClient("", ""),
		seasonPageEnabled: true,
		finish:            finishConfig{sonarr: sonarr.NewClient("", "")},
		radarr:            radarr.NewClient("", ""),
	}
}

// boolField reads a switch; a missing field means def.
func boolField(fields map[string]*structpb.Value, key string, def bool) bool {
	v, ok := fields[key]
	if !ok || v == nil {
		return def
	}
	if b, isBool := v.GetKind().(*structpb.Value_BoolValue); isBool {
		return b.BoolValue
	}
	return def
}

// configure reads the "silo", "finish" and "radarr" settings entries declared in
// manifest.json.
func (s *server) configure(_ context.Context, entries []*pluginv1.ConfigEntry) error {
	var apiKey, baseURL string
	pageEnabled := true
	finish := finishConfig{}
	var sonarrURL, sonarrKey, radarrURL, radarrKey string
	for _, entry := range entries {
		fields := entry.GetValue().GetFields()
		switch entry.GetKey() {
		case "silo":
			apiKey = strings.TrimSpace(fields["api_key"].GetStringValue())
			baseURL = strings.TrimSpace(fields["base_url"].GetStringValue())
			pageEnabled = boolField(fields, "season_page_enabled", true)
		case "finish":
			finish.enabled = boolField(fields, "enabled", false)
			finish.profile = strings.TrimSpace(fields["profile"].GetStringValue())
			sonarrURL = strings.TrimSpace(fields["sonarr_url"].GetStringValue())
			sonarrKey = strings.TrimSpace(fields["sonarr_api_key"].GetStringValue())
		case "radarr":
			radarrURL = strings.TrimSpace(fields["url"].GetStringValue())
			radarrKey = strings.TrimSpace(fields["api_key"].GetStringValue())
		}
	}
	finish.sonarr = sonarr.NewClient(sonarrURL, sonarrKey)
	s.mu.Lock()
	s.silo = silo.NewClient(baseURL, apiKey)
	s.seasonPageEnabled = pageEnabled
	s.finish = finish
	s.radarr = radarr.NewClient(radarrURL, radarrKey)
	s.mu.Unlock()
	s.profilesMu.Lock()
	s.owner, s.profiles, s.profilesFetched = silo.KeyOwner{}, nil, time.Time{}
	s.profilesMu.Unlock()
	s.res.reset()
	slog.Info("anime-season: configured", "api_key_set", apiKey != "", "base_url_set", baseURL != "",
		"season_page", pageEnabled, "finish", finish.enabled, "sonarr_key_set", sonarrKey != "", "sonarr_url_set", sonarrURL != "",
		"radarr_key_set", radarrKey != "", "radarr_url_set", radarrURL != "")
	return nil
}

func (s *server) pageEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.seasonPageEnabled
}

// handleFinishRun starts a Finish check from the page. Only the account the
// Silo key belongs to may start it. The run continues on its own context; the
// page gets the summary, or "still running" after requestWait.
func (s *server) handleFinishRun(ctx context.Context, viewer httproute.Viewer) (*pluginv1.HandleHTTPResponse, error) {
	if !s.finishSettings().enabled {
		return jsonError(http.StatusConflict, "The Finish module is switched off."), nil
	}
	c := s.client()
	if !c.Configured() {
		return jsonError(http.StatusConflict, "No Silo API key is set."), nil
	}
	owner, _, err := s.keyProfiles(ctx, c)
	if err != nil {
		return siloError(err), nil
	}
	if strconv.Itoa(viewer.UserID) != owner.UserID {
		return jsonError(http.StatusForbidden, "Only the account the API key belongs to may start the check."), nil
	}
	type result struct {
		sum RunSummary
		err error
	}
	done := make(chan result, 1)
	go func() {
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		sum, err := s.runFinish(bg)
		if err != nil && !errors.Is(err, errFinishBusy) {
			slog.Warn("anime-season: finish: run from page failed", "error", err)
		}
		done <- result{sum, err}
	}()
	select {
	case r := <-done:
		if errors.Is(r.err, errFinishBusy) {
			return jsonError(http.StatusConflict, "A check is already running."), nil
		}
		if r.err != nil {
			return jsonError(http.StatusBadGateway, "Check failed: "+r.err.Error()), nil
		}
		return jsonOK(r.sum)
	case <-time.After(s.requestWait):
		raw, _ := json.Marshal(map[string]string{"state": "running", "message": "The check is still running; the result will be in the plugin log."})
		return &pluginv1.HandleHTTPResponse{StatusCode: http.StatusAccepted, Headers: jsonHeaders(), Body: raw}, nil
	}
}

func (s *server) client() *silo.Client {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.silo
}

// routePath reduces the path the host passes to the plugin-relative part.
var pluginPrefix = regexp.MustCompile(`^.*?/plugin-content/plugins/[^/]+`)

func routePath(p string) string {
	if i := strings.IndexByte(p, '?'); i >= 0 {
		p = p[:i]
	}
	p = pluginPrefix.ReplaceAllString(p, "")
	if p == "" {
		return "/"
	}
	return p
}

// Handle serves the page and its small JSON API.
func (s *server) Handle(ctx context.Context, req *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	viewer, ok := httproute.ViewerOf(req)
	if !ok {
		return jsonError(http.StatusUnauthorized, "Please sign in to Silo."), nil
	}
	path := routePath(req.GetPath())
	switch {
	case req.GetMethod() == http.MethodGet && (path == "/" || path == "/index.html"):
		return &pluginv1.HandleHTTPResponse{
			StatusCode: http.StatusOK,
			Headers: map[string]string{
				"Content-Type":           "text/html; charset=utf-8",
				"Cache-Control":          "no-store",
				"X-Content-Type-Options": "nosniff",
				"Referrer-Policy":        "no-referrer",
			},
			Body: indexHTML,
		}, nil
	case req.GetMethod() == http.MethodGet && path == "/api/seasons":
		if !s.pageEnabled() {
			return jsonOK(map[string]bool{"disabled": true, "finish_enabled": s.finishSettings().enabled})
		}
		return s.handleSeasons(ctx, viewer)
	case req.GetMethod() == http.MethodPost && path == "/api/finish-run":
		return s.handleFinishRun(ctx, viewer)
	case req.GetMethod() == http.MethodGet && path == "/api/detail":
		return s.handleDetail(ctx, viewer, req.GetQuery())
	case req.GetMethod() == http.MethodGet && path == "/api/search":
		return s.handleSearch(ctx, viewer, req.GetQuery())
	case req.GetMethod() == http.MethodPost && path == "/api/request":
		if !s.pageEnabled() {
			return jsonError(http.StatusForbidden, "The season page is switched off."), nil
		}
		return s.handleRequest(ctx, viewer, req)
	}
	return jsonError(http.StatusNotFound, "Not found."), nil
}

// actingProfile returns the viewer's profile when the plugin may act for
// it: the API key's account must own it. It returns the reason when
// requests are not possible.
func (s *server) actingProfile(ctx context.Context, viewer httproute.Viewer) (string, string) {
	c := s.client()
	if !c.Configured() {
		return "", "Requests are not set up yet: an admin has to enter a Silo API key in the plugin settings."
	}
	if viewer.ProfileID == "" {
		return "", "No profile selected. Please choose a profile in Silo and open the page again."
	}
	owner, profiles, err := s.keyProfiles(ctx, c)
	if err != nil {
		slog.Warn("anime-season: key owner/profiles", "error", err)
		return "", "Silo rejected the API key or cannot be reached (the key must be allowed to read its own account and profiles)."
	}
	// Profile IDs repeat across accounts: the account must match first.
	if strconv.Itoa(viewer.UserID) != owner.UserID {
		return "", "Requests from this page only work for the account the API key belongs to."
	}
	p, ok := profiles[viewer.ProfileID]
	if !ok {
		return "", "Requests from this page only work for profiles of the account the API key belongs to."
	}
	if p.RequestsAllowed != nil && !*p.RequestsAllowed {
		return "", "This profile may not make requests."
	}
	return viewer.ProfileID, ""
}

func (s *server) keyProfiles(ctx context.Context, c *silo.Client) (silo.KeyOwner, map[string]silo.Profile, error) {
	s.profilesMu.Lock()
	defer s.profilesMu.Unlock()
	if s.profiles != nil && s.now().Sub(s.profilesFetched) < 10*time.Minute {
		return s.owner, s.profiles, nil
	}
	owner, err := c.Owner(ctx)
	if err != nil {
		return silo.KeyOwner{}, nil, err
	}
	list, err := c.Profiles(ctx)
	if err != nil {
		return silo.KeyOwner{}, nil, err
	}
	m := make(map[string]silo.Profile, len(list))
	for _, p := range list {
		m[p.ID] = p
	}
	s.owner, s.profiles, s.profilesFetched = owner, m, s.now()
	return owner, m, nil
}

type seasonsResponse struct {
	Seasons       []SeasonView `json:"seasons"`
	CanRequest    bool         `json:"can_request"`
	RequestReason string       `json:"request_reason,omitempty"`
	Viewer        string       `json:"viewer,omitempty"`
	Warnings      []string     `json:"warnings,omitempty"`
	FinishEnabled bool         `json:"finish_enabled"`
	// Resolving: titles are still being looked up; the page asks again.
	Resolving bool `json:"resolving,omitempty"`
}

func (s *server) handleSeasons(ctx context.Context, viewer httproute.Viewer) (*pluginv1.HandleHTTPResponse, error) {
	began := time.Now()
	out := seasonsResponse{Viewer: firstNonEmpty(viewer.ProfileName, viewer.UserName), FinishEnabled: s.finishSettings().enabled}
	entries, err := s.mapping.Entries(ctx)
	if err != nil {
		slog.Warn("anime-season: mapping", "error", err)
		out.Warnings = append(out.Warnings, "The mapping list (AniList → TMDB) cannot be reached right now; requests only work through the search.")
		entries = map[int]mapping.Entry{}
	}
	s.mu.RLock()
	halfSet := s.finish.sonarr.KeyWithoutAddress() || s.radarr.KeyWithoutAddress()
	s.mu.RUnlock()
	if halfSet {
		out.Warnings = append(out.Warnings, "Sonarr or Radarr has an API key but no address in the plugin settings, so it is not used.")
	}
	current := anilist.SeasonOf(s.now())
	var all []*Item
	for i, season := range []anilist.Season{current, current.Next()} {
		view := SeasonView{Key: []string{"current", "next"}[i], Label: season.Label(), Items: []Item{}}
		media, err := s.anilist.Season(ctx, season)
		if err != nil {
			slog.Warn("anime-season: anilist", "season", season, "error", err)
			out.Warnings = append(out.Warnings, "AniList cannot be reached right now.")
		}
		for _, m := range media {
			it := buildItem(m, entries)
			if it.Year == 0 {
				it.Year = season.Year // AniList has no start date yet
			}
			view.Items = append(view.Items, it)
		}
		out.Seasons = append(out.Seasons, view)
	}
	for i := range out.Seasons {
		for j := range out.Seasons[i].Items {
			all = append(all, &out.Seasons[i].Items[j])
		}
	}
	profileID, reason := s.actingProfile(ctx, viewer)
	out.CanRequest, out.RequestReason = profileID != "", reason
	var requests []silo.Request
	if profileID != "" {
		if requests, err = s.client().MyRequests(ctx, profileID); err != nil {
			slog.Warn("anime-season: my requests", "error", err)
		}
	}
	arr := s.arrLists(ctx)
	s.loadMatches(ctx)
	mark := func() {
		s.applyMatches(all, arr)
		s.markPresence(ctx, all)
		for i := range out.Seasons {
			applyRequests(out.Seasons[i].Items, requests)
		}
		s.applyStates(profileID, all)
		s.applySonarrLists(all, arr.series)
		applyRadarr(all, arr.movies)
	}
	mark()
	if profileID != "" {
		if done := s.startResolve(ctx, profileID, all); done != nil {
			select {
			case <-done:
			case <-time.After(min(s.resolveWait, 6*time.Second-time.Since(began))):
				// The host cuts a route off after 10 s.
			}
			mark()
			out.Resolving = s.resolvePending(profileID, all)
		}
		s.applyLinks(all, arr)
	}
	return jsonOK(out)
}

func (s *server) markPresence(ctx context.Context, items []*Item) {
	host := s.host()
	if host == nil {
		return
	}
	flat := make([]Item, len(items))
	for i, it := range items {
		flat[i] = *it
	}
	present := map[string]bool{}
	for kind, ids := range presenceIDs(flat) {
		for start := 0; start < len(ids); start += 100 {
			end := min(start+100, len(ids))
			found, err := host.CheckMediaPresence(ctx, "tmdb", kind, ids[start:end])
			if err != nil {
				slog.Warn("anime-season: presence", "error", err)
				continue
			}
			for id := range found {
				present[kind+":"+id] = true
			}
		}
	}
	for _, it := range items {
		if it.Target == nil {
			continue
		}
		kind := "tv"
		if it.Target.MediaType == "movie" {
			kind = "movie"
		}
		it.InLibrary = present[kind+":"+strconv.Itoa(it.Target.TMDBID)]
	}
}

func queryString(q *structpb.Struct, key string) string {
	if q == nil {
		return ""
	}
	v, ok := q.GetFields()[key]
	if !ok {
		return ""
	}
	if list := v.GetListValue(); list != nil && len(list.GetValues()) > 0 {
		return strings.TrimSpace(list.GetValues()[0].GetStringValue())
	}
	if n, ok := v.GetKind().(*structpb.Value_NumberValue); ok {
		return strconv.FormatInt(int64(n.NumberValue), 10)
	}
	return strings.TrimSpace(v.GetStringValue())
}

func validMediaType(t string) bool { return t == "movie" || t == "series" }

func (s *server) handleDetail(ctx context.Context, viewer httproute.Viewer, q *structpb.Struct) (*pluginv1.HandleHTTPResponse, error) {
	profileID, reason := s.actingProfile(ctx, viewer)
	if profileID == "" {
		return jsonError(http.StatusForbidden, reason), nil
	}
	mediaType := queryString(q, "media_type")
	tmdbID, err := strconv.Atoi(queryString(q, "tmdb_id"))
	if !validMediaType(mediaType) || err != nil || tmdbID <= 0 {
		return jsonError(http.StatusBadRequest, "Invalid parameters."), nil
	}
	raw, err := s.client().Detail(ctx, profileID, mediaType, tmdbID)
	if err != nil {
		return siloError(err), nil
	}
	return rawJSON(raw), nil
}

func (s *server) handleSearch(ctx context.Context, viewer httproute.Viewer, q *structpb.Struct) (*pluginv1.HandleHTTPResponse, error) {
	profileID, reason := s.actingProfile(ctx, viewer)
	if profileID == "" {
		return jsonError(http.StatusForbidden, reason), nil
	}
	query := queryString(q, "q")
	mediaType := queryString(q, "media_type")
	if query == "" || len(query) > 200 || (mediaType != "" && !validMediaType(mediaType)) {
		return jsonError(http.StatusBadRequest, "Invalid search."), nil
	}
	raw, err := s.client().Search(ctx, profileID, query, mediaType)
	if err != nil {
		return siloError(err), nil
	}
	return rawJSON(raw), nil
}

type requestBody struct {
	MediaType  string  `json:"media_type"`
	TMDBID     int     `json:"tmdb_id"`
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
	create := silo.CreateRequest{
		MediaType:  body.MediaType,
		TMDBID:     body.TMDBID,
		Title:      body.Title,
		Year:       body.Year,
		PosterPath: body.PosterPath,
		Seasons:    body.Seasons,
	}
	// Silo forwards a request to Seerr/Sonarr/Radarr before it answers,
	// which can take longer than the host gives a plugin route (10 s). The
	// request must not be cut off halfway, so it runs on its own context
	// and the page gets an "accepted" answer if it is still running.
	type result struct {
		raw []byte
		err error
	}
	done := make(chan result, 1)
	client := s.client()
	go func() {
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		raw, err := client.Create(bg, profileID, create)
		if err != nil {
			slog.Warn("anime-season: request failed", "media_type", create.MediaType, "tmdb_id", create.TMDBID, "error", err)
		} else {
			s.res.forgetState(profileID, create.MediaType, create.TMDBID)
			slog.Info("anime-season: requested", "media_type", create.MediaType, "tmdb_id", create.TMDBID, "seasons", create.Seasons)
		}
		done <- result{raw, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return siloError(r.err), nil
		}
		return &pluginv1.HandleHTTPResponse{StatusCode: http.StatusCreated, Headers: jsonHeaders(), Body: r.raw}, nil
	case <-time.After(s.requestWait):
		raw, _ := json.Marshal(map[string]string{"state": "pending", "message": "Request sent, Silo is still processing it."})
		return &pluginv1.HandleHTTPResponse{StatusCode: http.StatusAccepted, Headers: jsonHeaders(), Body: raw}, nil
	}
}

func jsonHeaders() map[string]string {
	return map[string]string{
		"Content-Type":           "application/json; charset=utf-8",
		"Cache-Control":          "no-store",
		"X-Content-Type-Options": "nosniff",
	}
}

func jsonOK(v any) (*pluginv1.HandleHTTPResponse, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return rawJSON(raw), nil
}

func rawJSON(raw []byte) *pluginv1.HandleHTTPResponse {
	return &pluginv1.HandleHTTPResponse{StatusCode: http.StatusOK, Headers: jsonHeaders(), Body: raw}
}

func jsonError(status int, message string) *pluginv1.HandleHTTPResponse {
	raw, _ := json.Marshal(map[string]string{"error": message})
	return &pluginv1.HandleHTTPResponse{StatusCode: int32(status), Headers: jsonHeaders(), Body: raw}
}

// siloError turns a Silo API failure into a message for the page. Silo's
// own problem text (e.g. a request limit) is shown as is.
func siloError(err error) *pluginv1.HandleHTTPResponse {
	var apiErr *silo.APIError
	if errors.As(err, &apiErr) {
		slog.Warn("anime-season: silo answered", "status", apiErr.Status, "error", err)
		msg := firstNonEmpty(apiErr.Detail, apiErr.Title, "Silo rejected the request.")
		status := apiErr.Status
		if status == http.StatusUnauthorized {
			msg = "Silo rejected the API key."
			status = http.StatusBadGateway
		}
		return jsonError(status, msg)
	}
	slog.Warn("anime-season: silo", "error", err)
	return jsonError(http.StatusBadGateway, "Silo cannot be reached right now.")
}

func main() {
	s := newServer()
	runtime.ServeManifestWithOptions(manifestJSON, version, runtime.CapabilityServers{
		HttpRoutes:    s,
		ScheduledTask: scheduledTask{s: s},
	}, runtime.WithConfigure(s.configure))
}
