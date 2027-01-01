package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Maomao63/silo-plugin-anime-season-manager/anilist"
	"github.com/Maomao63/silo-plugin-anime-season-manager/mapping"
	"github.com/Maomao63/silo-plugin-anime-season-manager/radarr"
	"github.com/Maomao63/silo-plugin-anime-season-manager/silo"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	publicmanifest "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtimehost"
)

func TestManifestLoads(t *testing.T) {
	m, err := publicmanifest.Load(manifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	routes := m.GetHttpRoutes()
	if len(routes) != 6 || routes[2].GetPath() != "/api/finish-run" || !routes[0].GetNavigable() || routes[0].GetNavigationKind() != "user" || routes[0].GetAccess() != "authenticated" {
		t.Fatalf("routes: %+v", routes)
	}
}

// Silo shows a text field for every schema property without a form field, so
// each property needs one, and each field a property.
func TestSettingsMatchForm(t *testing.T) {
	m, err := publicmanifest.Load(manifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range m.GetGlobalConfigSchema() {
		var schema struct {
			Properties map[string]any `json:"properties"`
		}
		if err := json.Unmarshal([]byte(entry.GetJsonSchema()), &schema); err != nil {
			t.Fatal(err)
		}
		for _, f := range entry.GetAdminForm().GetFields() {
			if _, ok := schema.Properties[f.GetKey()]; !ok {
				t.Errorf("%s: field %s is not in the schema", entry.GetKey(), f.GetKey())
			}
			delete(schema.Properties, f.GetKey())
		}
		for key := range schema.Properties {
			t.Errorf("%s: Silo would show a bare text field for %s", entry.GetKey(), key)
		}
	}
}

func TestSeasons(t *testing.T) {
	cases := []struct {
		date string
		cur  string
		next string
	}{
		{"2026-12-13", "Fall 2026", "Winter 2027"},
		{"2027-01-01", "Winter 2027", "Spring 2027"},
		{"2027-06-30", "Spring 2027", "Summer 2027"},
		{"2027-07-01", "Summer 2027", "Fall 2027"},
	}
	for _, tc := range cases {
		d, _ := time.Parse("2006-01-02", tc.date)
		s := anilist.SeasonOf(d)
		if s.Label() != tc.cur || s.Next().Label() != tc.next {
			t.Errorf("%s: %s/%s", tc.date, s.Label(), s.Next().Label())
		}
	}
}

func TestRoutePath(t *testing.T) {
	for in, want := range map[string]string{
		"/api/v2/plugin-content/plugins/7/api/seasons": "/api/seasons",
		"/api/v2/plugin-content/plugins/7/":            "/",
		"/api/v2/plugin-content/plugins/7":             "/",
		"/api/seasons?x=1":                             "/api/seasons",
		"/":                                            "/",
		"":                                             "/",
	} {
		if got := routePath(in); got != want {
			t.Errorf("routePath(%q) = %q, want %q", in, got, want)
		}
	}
}

func media(id int, format string, prequels ...int) anilist.Media {
	var m anilist.Media
	m.ID, m.Format = id, format
	m.Title.English = "Title " + format
	for _, p := range prequels {
		var e struct {
			RelationType string `json:"relationType"`
			Node         struct {
				ID     int    `json:"id"`
				Type   string `json:"type"`
				Format string `json:"format"`
			} `json:"node"`
		}
		e.RelationType = "PREQUEL"
		e.Node.ID, e.Node.Type = p, "ANIME"
		m.Relations.Edges = append(m.Relations.Edges, e)
	}
	return m
}

func TestResolveTarget(t *testing.T) {
	entries := map[int]mapping.Entry{
		1: {AniListID: 1, TMDBTV: 100, TMDBSeason: 2},
		2: {AniListID: 2, TMDBMovies: []int{500}},
		3: {AniListID: 3, TMDBTV: 300, TMDBSeason: 1},
		4: {AniListID: 4, TMDBTV: 400}, // no season known
	}
	if got := resolveTarget(media(1, "TV"), entries); got == nil || *got != (Target{MediaType: "series", TMDBID: 100, Season: 2, Source: "list"}) {
		t.Errorf("direct series: %+v", got)
	}
	if got := resolveTarget(media(2, "MOVIE"), entries); got == nil || got.MediaType != "movie" || got.TMDBID != 500 {
		t.Errorf("movie: %+v", got)
	}
	if got := resolveTarget(media(9, "TV", 3), entries); got == nil || *got != (Target{MediaType: "series", TMDBID: 300, Season: 2, Guessed: true, Source: "prequel"}) {
		t.Errorf("prequel: %+v", got)
	}
	if got := resolveTarget(media(9, "TV", 4), entries); got == nil || got.Season != 0 || !got.Guessed {
		t.Errorf("prequel without season: %+v", got)
	}
	if got := resolveTarget(media(9, "MOVIE", 3), entries); got != nil {
		t.Errorf("movie must not inherit the series: %+v", got)
	}
	if got := resolveTarget(media(9, "TV"), entries); got != nil {
		t.Errorf("unknown: %+v", got)
	}
}

func TestApplyRequests(t *testing.T) {
	items := []Item{
		{Target: &Target{MediaType: "series", TMDBID: 1, Season: 2}},
		{Target: &Target{MediaType: "series", TMDBID: 1, Season: 3}},
		{Target: &Target{MediaType: "movie", TMDBID: 5}},
		{Target: &Target{MediaType: "series", TMDBID: 7, Season: 1}},
		{Target: &Target{MediaType: "series", TMDBID: 8, Season: 1}},
		{Target: &Target{MediaType: "series", TMDBID: 1, Season: 0}}, // unknown season
	}
	applyRequests(items, []silo.Request{
		{MediaType: "series", TMDBID: 1, Seasons: []int64{2}, State: "pending", Outcome: "active"},
		{MediaType: "movie", TMDBID: 5, State: "available", Outcome: "active"},
		{MediaType: "series", TMDBID: 7, State: "approved"}, // whole series, long ago
		{MediaType: "series", TMDBID: 8, State: "declined", Outcome: "declined"},
	})
	want := []string{"pending", "", "available", "", "", ""}
	for i, w := range want {
		if items[i].Requested != w {
			t.Errorf("item %d: %q, want %q", i, items[i].Requested, w)
		}
	}
}

func TestParseMapping(t *testing.T) {
	raw := `[
	 {"anilist_id": 171018, "tvdb_id": 432832, "themoviedb_id": {"tv": 240411}, "season": {"tvdb": 1, "tmdb": 1}},
	 {"anilist_id": 5, "themoviedb_id": {"movie": [920167]}},
	 {"anilist_id": "broken"},
	 {"mal_id": 3}
	]`
	got, err := mapping.Parse(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[171018].TMDBTV != 240411 || got[171018].TMDBSeason != 1 || got[5].TMDBMovies[0] != 920167 {
		t.Fatalf("%+v", got)
	}
}

type fakeHost struct{}

func (fakeHost) CheckMediaPresence(_ context.Context, _, mediaType string, ids []string) (map[string]runtimehost.MediaPresence, error) {
	out := map[string]runtimehost.MediaPresence{}
	for _, id := range ids {
		if mediaType == "tv" && id == "240411" {
			out[id] = runtimehost.MediaPresence{ExternalID: id}
		}
	}
	return out, nil
}

// testServer wires the plugin to fake AniList, mapping and Silo services.
func testServer(t *testing.T) (*server, *atomic.Value) {
	t.Helper()
	anilistSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), `"FALL"`) {
			_, _ = w.Write([]byte(`{"data":{"Page":{"pageInfo":{"hasNextPage":false},"media":[
				{"id":171018,"format":"TV","title":{"english":"Dan Da Dan","romaji":"Dandadan"},"genres":["Action"],"coverImage":{"extraLarge":"https://img/x.jpg"},"startDate":{"year":2026,"month":10,"day":3}},
				{"id":9,"format":"TV","title":{"romaji":"Unknown"},"genres":[]}]}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"Page":{"pageInfo":{"hasNextPage":false},"media":[]}}}`))
	}))
	t.Cleanup(anilistSrv.Close)
	mappingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"anilist_id":171018,"themoviedb_id":{"tv":240411},"season":{"tvdb":1,"tmdb":1}}]`))
	}))
	t.Cleanup(mappingSrv.Close)

	var lastCreate atomic.Value
	siloSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sa_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/api/v2/account/me":
			_, _ = w.Write([]byte(`{"id":"1","username":"alice","role":"admin"}`))
		case r.URL.Path == "/api/v2/profiles":
			_, _ = w.Write([]byte(`{"items":[{"id":"p1","name":"Alice","requests_allowed":true}]}`))
		case r.URL.Path == "/api/v2/requests/mine":
			_, _ = w.Write([]byte(`{"items":[],"page":{"has_more":false}}`))
		case r.URL.Path == "/api/v2/requests" && r.Method == http.MethodPost:
			if r.Header.Get("X-Profile-Id") != "p1" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			body, _ := io.ReadAll(r.Body)
			lastCreate.Store(string(body))
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"r1","state":"pending"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(siloSrv.Close)

	s := newServer()
	s.anilist.SetEndpoint(anilistSrv.URL)
	s.mapping.SetURL(mappingSrv.URL)
	s.now = func() time.Time { return time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC) }
	s.host = func() presenceChecker { return fakeHost{} }
	value, _ := structpb.NewStruct(map[string]any{"api_key": "sa_test", "base_url": siloSrv.URL})
	if err := s.configure(context.Background(), []*pluginv1.ConfigEntry{{Key: "silo", Value: value}}); err != nil {
		t.Fatal(err)
	}
	return s, &lastCreate
}

func viewerHeaders(profile string) map[string]string {
	return map[string]string{"X-Silo-User-Id": "1", "X-Silo-Profile-Id": profile, "X-Silo-Profile-Name": "Alice"}
}

func TestOtherAccountSameProfileID(t *testing.T) {
	s, _ := testServer(t)
	h := viewerHeaders("p1")
	h["X-Silo-User-Id"] = "2" // another account whose profile has the same ID
	h["Content-Type"] = "application/json"
	r, _ := s.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "POST", Path: "/api/request", Headers: h,
		Body: []byte(`{"media_type":"series","tmdb_id":240411,"title":"X","seasons":[1]}`)})
	if r.GetStatusCode() != http.StatusForbidden {
		t.Fatalf("other account: %d %s", r.GetStatusCode(), r.GetBody())
	}
}

func TestHandleSeasonsAndRequest(t *testing.T) {
	s, lastCreate := testServer(t)
	ctx := context.Background()

	resp, err := s.Handle(ctx, &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/api/v2/plugin-content/plugins/7/api/seasons", Headers: viewerHeaders("p1")})
	if err != nil || resp.GetStatusCode() != 200 {
		t.Fatalf("seasons: %v %d %s", err, resp.GetStatusCode(), resp.GetBody())
	}
	var out seasonsResponse
	if err := json.Unmarshal(resp.GetBody(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.CanRequest || len(out.Seasons) != 3 || out.Seasons[0].Label != "Summer 2026" || out.Seasons[0].Key != "last" ||
		out.Seasons[1].Label != "Fall 2026" || out.Seasons[1].Key != "current" || out.Seasons[2].Label != "Winter 2027" || out.Seasons[2].Key != "next" {
		t.Fatalf("%+v", out)
	}
	items := out.Seasons[1].Items
	if len(items) != 2 || items[0].Target == nil || items[0].Target.TMDBID != 240411 || !items[0].InLibrary || items[1].Target != nil {
		t.Fatalf("items: %+v", items)
	}

	// Request: JSON only, valid fields only, acting as the viewer's profile.
	post := func(profile, contentType, body string) *pluginv1.HandleHTTPResponse {
		h := viewerHeaders(profile)
		h["Content-Type"] = contentType
		r, err := s.Handle(ctx, &pluginv1.HandleHTTPRequest{Method: "POST", Path: "/api/request", Headers: h, Body: []byte(body)})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := post("p1", "text/plain", `{}`); r.GetStatusCode() != http.StatusUnsupportedMediaType {
		t.Errorf("form post: %d", r.GetStatusCode())
	}
	if r := post("p1", "application/json", `{"media_type":"series","tmdb_id":240411,"title":"Dan Da Dan","seasons":[0]}`); r.GetStatusCode() != http.StatusBadRequest {
		t.Errorf("season 0: %d", r.GetStatusCode())
	}
	if r := post("other", "application/json", `{"media_type":"series","tmdb_id":240411,"title":"X"}`); r.GetStatusCode() != http.StatusForbidden {
		t.Errorf("foreign profile: %d", r.GetStatusCode())
	}
	if r := post("p1", "application/json", `{"media_type":"series","tmdb_id":240411,"title":"Dan Da Dan","seasons":[2]}`); r.GetStatusCode() != http.StatusCreated {
		t.Errorf("create: %d %s", r.GetStatusCode(), r.GetBody())
	}
	if got, _ := lastCreate.Load().(string); !strings.Contains(got, `"seasons":[2]`) || !strings.Contains(got, `"tmdb_id":240411`) {
		t.Errorf("forwarded body: %s", got)
	}

	// No viewer: refused.
	if r, _ := s.Handle(ctx, &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/"}); r.GetStatusCode() != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", r.GetStatusCode())
	}
	// Page itself.
	if r, _ := s.Handle(ctx, &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/api/v2/plugin-content/plugins/7/", Headers: viewerHeaders("p1")}); r.GetStatusCode() != 200 || !strings.Contains(string(r.GetBody()), "Anime Season Manager") {
		t.Errorf("page: %d", r.GetStatusCode())
	}
}

// A title of the last season is found when it is requested, not only shown.
func TestLastSeasonCanBeRequested(t *testing.T) {
	s, _ := testServer(t)
	s.now = func() time.Time { return time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC) }
	if it := s.seasonItem(context.Background(), 171018); it == nil || it.Title != "Dan Da Dan" {
		t.Fatalf("last season: %+v", it)
	}
	s.now = func() time.Time { return time.Date(2027, 4, 2, 12, 0, 0, 0, time.UTC) }
	if it := s.seasonItem(context.Background(), 171018); it != nil {
		t.Fatalf("no longer on the page: %+v", it)
	}
}

func TestNoKeyStillLists(t *testing.T) {
	s, _ := testServer(t)
	_ = s.configure(context.Background(), nil)
	resp, _ := s.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/api/seasons", Headers: viewerHeaders("p1")})
	var out seasonsResponse
	_ = json.Unmarshal(resp.GetBody(), &out)
	if out.CanRequest || out.RequestReason == "" || len(out.Seasons[1].Items) != 2 {
		t.Fatalf("%+v", out)
	}
}

func TestSlowRequestIsAccepted(t *testing.T) {
	release := make(chan struct{})
	finished := make(chan struct{})
	siloSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/account/me":
			_, _ = w.Write([]byte(`{"id":"1"}`))
		case "/api/v2/profiles":
			_, _ = w.Write([]byte(`{"items":[{"id":"p1"}]}`))
		case "/api/v2/requests":
			<-release // Silo still talking to Sonarr
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"r1"}`))
			close(finished)
		}
	}))
	defer siloSrv.Close()
	s := newServer()
	s.requestWait = 50 * time.Millisecond
	value, _ := structpb.NewStruct(map[string]any{"api_key": "sa_test", "base_url": siloSrv.URL})
	_ = s.configure(context.Background(), []*pluginv1.ConfigEntry{{Key: "silo", Value: value}})

	ctx, cancel := context.WithCancel(context.Background())
	h := viewerHeaders("p1")
	h["Content-Type"] = "application/json"
	r, _ := s.Handle(ctx, &pluginv1.HandleHTTPRequest{Method: "POST", Path: "/api/request", Headers: h,
		Body: []byte(`{"media_type":"series","tmdb_id":5,"title":"X","seasons":[1]}`)})
	if r.GetStatusCode() != http.StatusAccepted {
		t.Fatalf("slow request: %d %s", r.GetStatusCode(), r.GetBody())
	}
	cancel() // the host gives up on the route; the request must still finish
	close(release)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("request was cut off")
	}
}

// A key without its address is not used, and the page says so.
func TestKeyWithoutAddress(t *testing.T) {
	s, _ := testServer(t)
	s.radarr = radarr.NewClient("", "k")
	if s.radarr.Configured() {
		t.Error("configured without an address")
	}
	resp, err := s.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/api/seasons", Headers: viewerHeaders("p1")})
	if err != nil || !strings.Contains(string(resp.GetBody()), "no address in the plugin settings") {
		t.Errorf("%v %s", err, resp.GetBody())
	}
}

// Every message the server sends the page has a German text in the page.
func TestMessagesTranslated(t *testing.T) {
	var src []byte
	for _, name := range []string{"main.go", "request.go", "addtarget.go", "direct.go"} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		src = append(src, raw...)
	}
	found := 0
	for _, re := range []string{`jsonError\([^"\n]*"([^"]+)"\)`, `return "", "([^"]+)"`, `out\.Warnings, "([^"]+)"`, `"message": "([^"]+)"`, `"message"\] = "([^"]+)"`, `refuse\([^"\n]*"([^"]+)"\)`, `"warning"\] = "([^"]+)"`} {
		for _, m := range regexp.MustCompile(re).FindAllStringSubmatch(string(src), -1) {
			found++
			if !strings.Contains(string(indexHTML), `"`+m[1]+`": "`) {
				t.Errorf("no German text for %q", m[1])
			}
		}
	}
	if found < 28 {
		t.Errorf("only %d messages found", found)
	}
}
