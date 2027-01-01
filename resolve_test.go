package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Maomao63/silo-plugin-anime-season-manager/anilist"
	"github.com/Maomao63/silo-plugin-anime-season-manager/mapping"
	"github.com/Maomao63/silo-plugin-anime-season-manager/radarr"
	"github.com/Maomao63/silo-plugin-anime-season-manager/silo"
	"github.com/Maomao63/silo-plugin-anime-season-manager/sonarr"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"
)

func wound() *Item {
	return &Item{AniListID: 214049, Title: "Wound & Bandage", TitleRomaji: "Kizuguchi to Houtai", Format: "TV", Year: 2027, Start: "2027-01-10"}
}

func TestBest(t *testing.T) {
	r := func(id int, title string, year int, date string) searchResult {
		return searchResult{MediaType: "series", TMDBID: id, Title: title, Year: year, ReleaseDate: date}
	}
	mercedes := &Item{Title: "Mercedes and the Waning Moon", Format: "TV", Year: 2027, Start: "2027-01-10"}
	synonym := *mercedes
	synonym.titles = []string{"Mercedes and the Waning Moon: The Dungeoneering Feats of a Discarded Vampire Aristocrat"}
	mini := &Item{Title: "My Girlfriend's Friend Mini Anime", Format: "TV_SHORT", Year: 2026, Start: "2026-10-05"}
	sequel := wound()
	sequel.sequel = true
	const long = "Mercedes and the Waning Moon: The Dungeoneering Feats of a Discarded Vampire Aristocrat"
	for name, c := range map[string]struct {
		it      *Item
		results []searchResult
		want    int
	}{
		"title and year":           {wound(), []searchResult{r(1, "Wound and Bandage", 2027, "")}, 1},
		"accents, case, year":      {&Item{Title: "MURCIÉLAGO", Year: 2027}, []searchResult{r(1, "Murcielago (2027)", 2027, "")}, 1},
		"old namesake":             {wound(), []searchResult{r(1, "Wound & Bandage", 2009, "2009-01-10")}, 0},
		"date decides":             {wound(), []searchResult{r(1, "Wound & Bandage", 2027, "2027-03-01"), r(2, "Wound & Bandage", 2027, "2027-01-11")}, 2},
		"ambiguous":                {wound(), []searchResult{r(1, "Wound & Bandage", 2027, ""), r(2, "Wound & Bandage", 2027, "")}, 0},
		"same week only":           {wound(), []searchResult{r(1, "Bandage Club", 2027, "2027-01-10")}, 0},
		"half a year apart":        {wound(), []searchResult{r(1, "Wound & Bandage", 2027, "2027-09-10")}, 0},
		"sequel, season before":    {sequel, []searchResult{r(1, "Wound & Bandage", 2026, "2026-10-10")}, 0},
		"subtitle, same date":      {mercedes, []searchResult{r(1, long, 2027, "2027-01-10")}, 1},
		"subtitle, undated":        {mercedes, []searchResult{r(1, long, 0, "")}, 0},
		"subtitle by synonym":      {&synonym, []searchResult{r(1, long, 0, "")}, 1},
		"by-product, not the show": {mini, []searchResult{r(1, "My Girlfriend's Friend", 2026, "2026-10-05")}, 0},
	} {
		got := 0
		if i := best(c.it, c.results, resultCandidate); i >= 0 {
			got = c.results[i].TMDBID
		}
		if got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
	if normTitle("ガ") == normTitle("カ") {
		t.Error("voiced kana must stay different")
	}
}

// The mapping list names TVDB IDs that no longer exist.
func TestFindSonarrStaleID(t *testing.T) {
	series := map[int]sonarr.Series{480889: {TVDBID: 480889, Title: "Uncle's Obsession with Cute Things", FirstAired: "2026-10-04", Year: 2026}}
	it := &Item{Title: "Uncle's Obsession with Cute Things", Format: "TV", Year: 2026, Start: "2026-10-04", tvdbID: 470200, tvdbSeason: 1}
	if sr, season, ok := findSonarr(it, series); !ok || sr.TVDBID != 480889 || season != 1 {
		t.Errorf("%+v %d %v", sr, season, ok)
	}
}

func TestApplySonarr(t *testing.T) {
	series := map[int]sonarr.Series{
		480173: {TVDBID: 480173, TMDBID: 77, Title: "Kizu", AltTitles: []string{"Kizuguchi to Houtai"}, Year: 2027, Monitored: true, Seasons: []sonarr.SeasonStats{{Number: 1, Monitored: true}}},
		5:      {TVDBID: 5, Title: "Lang", Year: 2020, Monitored: true, Seasons: []sonarr.SeasonStats{{Number: 1, Monitored: true, FileCount: 12}, {Number: 2, Monitored: true}, {Number: 3}}},
		6:      {TVDBID: 6, Title: "Einzeln", Year: 2027, Monitored: true, Seasons: []sonarr.SeasonStats{{Number: 1}}},
		8:      {TVDBID: 8, Title: "Aus", Year: 2027, Seasons: []sonarr.SeasonStats{{Number: 1}}},
	}
	items := []*Item{
		wound(),
		{Format: "TV", tvdbID: 5, tvdbSeason: 1, InLibrary: true},
		{Format: "TV", tvdbID: 5, tvdbSeason: 2, InLibrary: true},
		{Format: "TV", tvdbID: 5, tvdbSeason: 3, InLibrary: true},
		{Format: "MOVIE", Title: "Kizu", Year: 2027},
		{Format: "TV", Title: "Kizu", Year: 2027, Requested: "processing"},
		{Format: "TV", Title: "Kizu", Year: 2027, Requested: "completed"},
		{Format: "TV", tvdbID: 5, tvdbSeason: 1, InLibrary: true, Requested: "processing"}, // some episodes are there
		{Format: "TV", tvdbID: 5, tvdbSeason: 3, Requested: "pending"},                     // season not monitored
		{Format: "TV", Title: "Anders", Requested: "processing", Target: &Target{MediaType: "series", TMDBID: 77}},
		// Sonarr may monitor single episodes and leave the season itself off.
		{Format: "TV", tvdbID: 6, tvdbSeason: 1, Requested: "processing"},
		{Format: "TV", tvdbID: 6, tvdbSeason: 1},
		{Format: "TV", tvdbID: 6, tvdbSeason: 1, InLibrary: true},
		{Format: "TV", tvdbID: 6, tvdbSeason: 1, Requested: "pending"}, // waits for approval
		{Format: "TV", tvdbID: 5, tvdbSeason: 3, Requested: "approved"},
		{Format: "TV", tvdbID: 5, tvdbSeason: 4, Requested: "queued"}, // season not listed yet
		{Format: "TV", tvdbID: 5, tvdbSeason: 3},                      // a sequel can still be requested
		{Format: "TV", tvdbID: 8, tvdbSeason: 1, Requested: "downloading"},
		{Format: "TV", tvdbID: 8, tvdbSeason: 1},
		{Format: "TV", Title: "Fehlt", Requested: "processing"},
	}
	applySonarr(items, series, nil)
	for i, want := range []string{"in_sonarr", "", "in_sonarr", "", "", "in_sonarr", "completed", "in_sonarr", "pending", "in_sonarr",
		"in_sonarr", "in_sonarr", "", "pending", "in_sonarr", "in_sonarr", "", "in_sonarr", "", "processing"} {
		if items[i].Requested != want {
			t.Errorf("item %d: %q, want %q", i, items[i].Requested, want)
		}
	}
	s := newServer()
	it := wound()
	s.applyMatches([]*Item{it}, arrLists{series: series})
	if it.Target == nil || *it.Target != (Target{MediaType: "series", TMDBID: 77, Season: 1, Source: "sonarr"}) {
		t.Errorf("target: %+v", it.Target)
	}
}

func TestApplyLinks(t *testing.T) {
	s := newServer()
	s.finish.sonarr = sonarr.NewClient("http://sonarr.test/base/", "k")
	s.radarr = radarr.NewClient("http://radarr.test", "k")
	arr := arrLists{
		series: map[int]sonarr.Series{5: {TVDBID: 5, TMDBID: 50, Title: "Lang", Slug: "lang"}, 6: {TVDBID: 6, Title: "Ohne"}},
		movies: map[int]radarr.Movie{7: {TMDBID: 7, Title: "Film"}},
	}
	items := []*Item{
		{Format: "TV", tvdbID: 5, InLibrary: true},
		{Format: "ONA", Title: "Anders", Target: &Target{MediaType: "series", TMDBID: 50}},
		{Format: "MOVIE", Target: &Target{MediaType: "movie", TMDBID: 7}},
		{Format: "TV", tvdbID: 6},
		{Format: "TV", Title: "Unbekannt"},
	}
	s.applyLinks(items, arr)
	for i, want := range []string{"http://sonarr.test/base/series/lang", "http://sonarr.test/base/series/lang", "http://radarr.test/movie/7", "", ""} {
		if items[i].ArrURL != want || (want == "") != (items[i].ArrName == "") {
			t.Errorf("item %d: %q %q, want %q", i, items[i].ArrURL, items[i].ArrName, want)
		}
	}
}

func TestApplyRadarr(t *testing.T) {
	movies := map[int]radarr.Movie{
		7: {TMDBID: 7, Title: "Made in Abyss", AltTitles: []string{"Mezameru Shinpi"}, Year: 2026, Monitored: true},
		8: {TMDBID: 8, Title: "Aus", Year: 2026},
	}
	film := func(id int) *Target { return &Target{MediaType: "movie", TMDBID: id} }
	items := []*Item{
		{Format: "MOVIE", Title: "X", Target: film(7)},
		{Format: "MOVIE", Title: "Mezameru Shinpi", Year: 2026},
		{Format: "MOVIE", Title: "Mezameru Shinpi", Year: 2019},
		{Format: "MOVIE", Target: film(8)}, // not monitored
		{Format: "MOVIE", Target: film(7), InLibrary: true},
		{Format: "MOVIE", Target: film(7), Requested: "processing"},
		{Format: "TV", Target: &Target{MediaType: "series", TMDBID: 7}}, // a series with the same number
		{Format: "TV", Title: "Mezameru Shinpi", Year: 2026},
		{Format: "MOVIE", Target: film(8), Requested: "processing"},
	}
	applyRadarr(items, movies)
	for i, want := range []string{"in_radarr", "in_radarr", "", "", "", "in_radarr", "", "", "in_radarr"} {
		if items[i].Requested != want {
			t.Errorf("item %d: %q, want %q", i, items[i].Requested, want)
		}
	}
	it := &Item{Format: "MOVIE", Title: "Mezameru Shinpi", Year: 2026}
	newServer().applyMatches([]*Item{it}, arrLists{movies: movies})
	if it.Target == nil || *it.Target != (Target{MediaType: "movie", TMDBID: 7, Source: "radarr"}) {
		t.Errorf("target: %+v", it.Target)
	}
}

// The page reads Radarr with the key from the settings, and a Silo request
// state replaces "In Radarr".
func TestRadarrSetting(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("X-Api-Key") != "k" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`[{"tmdbId":7,"title":"Film","year":2026,"monitored":true}]`))
	}))
	defer srv.Close()
	s := newServer()
	value, _ := structpb.NewStruct(map[string]any{"api_key": "k", "url": srv.URL})
	_ = s.configure(context.Background(), []*pluginv1.ConfigEntry{{Key: "radarr", Value: value}})
	s.arrLists(context.Background())
	arr := s.arrLists(context.Background())
	if len(arr.movies) != 1 || arr.series != nil || calls != 1 {
		t.Fatalf("%+v, %d calls", arr, calls)
	}
	it := &Item{Format: "MOVIE", Target: &Target{MediaType: "movie", TMDBID: 7}}
	applyRadarr([]*Item{it}, arr.movies)
	s.res.putState(stateKey("p1", "movie", 7), titleState{request: "processing"})
	s.applyStates("p1", []*Item{it})
	if it.Requested != "processing" {
		t.Errorf("requested %q", it.Requested)
	}
}

func TestRequestedFor(t *testing.T) {
	st := titleState{request: "processing", seasons: map[int]seasonState{1: {available: true}, 2: {requested: true}}}
	for season, want := range map[int]string{0: "processing", 1: "", 2: "processing", 3: ""} {
		if got := st.requestedFor(&Target{MediaType: "series", Season: season}); got != want {
			t.Errorf("season %d: %q, want %q", season, got, want)
		}
	}
	st.seasons[3] = seasonState{}
	if got := st.requestedFor(&Target{MediaType: "series"}); got != "" {
		t.Errorf("a free season must stay requestable: %q", got)
	}
}

type memStore struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (s *memStore) ReadInstanceState(_ context.Context, key string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[key]
	return v, ok, nil
}
func (s *memStore) WriteInstanceState(_ context.Context, key string, v []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[key] = v
	return nil
}

// resolveServer is a plugin whose list does not know "Wound & Bandage", while
// Silo's search does and another profile has requested it.
func resolveServer(t *testing.T, genres string) (*server, *memStore, *atomic.Int32) {
	t.Helper()
	var searches atomic.Int32
	mux := http.NewServeMux()
	write := func(path, body string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
	}
	mux.HandleFunc("/anilist", func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Variables struct{ Season string } }
		_ = json.NewDecoder(r.Body).Decode(&q)
		media := ""
		if q.Variables.Season == "WINTER" {
			media = `{"id":214049,"format":"TV","title":{"english":"Wound & Bandage","romaji":"Kizuguchi to Houtai"},"startDate":{"year":2027,"month":1,"day":10}}`
		}
		_, _ = w.Write([]byte(`{"data":{"Page":{"pageInfo":{"hasNextPage":false},"media":[` + media + `]}}}`))
	})
	write("/mapping", `[{"anilist_id":214049,"mal_id":64600}]`)
	write("/api/v2/account/me", `{"id":"1"}`)
	write("/api/v2/profiles", `{"items":[{"id":"p1"}]}`)
	write("/api/v2/requests/mine", `{"items":[],"page":{}}`)
	mux.HandleFunc("/api/v2/requests/search", func(w http.ResponseWriter, _ *http.Request) {
		searches.Add(1)
		_, _ = w.Write([]byte(`{"results":[{"media_type":"series","tmdb_id":77,"title":"Wound & Bandage","year":2027,"release_date":"2027-01-10"}]}`))
	})
	write("/api/v2/requests/detail/series/77", `{"availability":"missing","genres":`+genres+`,"request":{"state":"processing"},"seasons":[{"season_number":1,"availability":"missing","requested":true}]}`)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	store := &memStore{m: map[string][]byte{}}
	s := newServer()
	s.anilist.SetEndpoint(srv.URL + "/anilist")
	s.mapping.SetURL(srv.URL + "/mapping")
	s.now = func() time.Time { return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC) }
	s.host = func() presenceChecker { return fakeHost{} }
	s.state = func() stateStore { return store }
	value, _ := structpb.NewStruct(map[string]any{"api_key": "sa_test", "base_url": srv.URL})
	_ = s.configure(context.Background(), []*pluginv1.ConfigEntry{{Key: "silo", Value: value}})
	return s, store, &searches
}

func seasonsOf(t *testing.T, s *server, query string) (seasonsResponse, string, bool) {
	t.Helper()
	req := &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/api/seasons", Headers: viewerHeaders("p1")}
	if query != "" {
		req.Query, _ = structpb.NewStruct(map[string]any{"version": query})
	}
	for range 200 {
		resp, err := s.Handle(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			seasonsResponse
			Version   string `json:"version"`
			Updating  bool   `json:"updating"`
			Unchanged bool   `json:"unchanged"`
		}
		if err := json.Unmarshal(resp.GetBody(), &out); err != nil {
			t.Fatalf("%v %s", err, resp.GetBody())
		}
		if !out.Updating {
			return out.seasonsResponse, out.Version, out.Unchanged
		}
		time.Sleep(2 * time.Millisecond) // the page asks again too
	}
	t.Fatal("still updating")
	return seasonsResponse{}, "", false
}

func nextItem(t *testing.T, s *server) (Item, bool) {
	t.Helper()
	out, _, _ := seasonsOf(t, s, "")
	if len(out.Seasons) != 3 || len(out.Seasons[2].Items) != 1 {
		t.Fatalf("%+v", out)
	}
	return out.Seasons[2].Items[0], out.Resolving
}

func TestUnmappedTitleIsFoundBySearch(t *testing.T) {
	s, store, searches := resolveServer(t, `["Animation"]`)
	it, resolving := nextItem(t, s)
	if resolving || it.Requested != "processing" || it.Target == nil || it.Target.TMDBID != 77 || it.Target.Season != 1 {
		t.Fatalf("item %+v target %+v resolving %v", it, it.Target, resolving)
	}
	if !strings.Contains(string(store.m[matchStateKey]), `"tmdb_id":77`) {
		t.Errorf("not saved: %s", store.m[matchStateKey])
	}
	// After a restart the saved match is used, without another search.
	s.res = resolver{}
	if it, _ = nextItem(t, s); it.Requested != "processing" || searches.Load() != 1 {
		t.Errorf("after restart: %q, %d searches", it.Requested, searches.Load())
	}
}

func TestLiveActionIsNotMatched(t *testing.T) {
	s, _, searches := resolveServer(t, `["Drama"]`)
	it, resolving := nextItem(t, s)
	if resolving || it.Target != nil || it.Requested != "" || it.Lookup != "unclear" {
		t.Fatalf("item %+v resolving %v", it, resolving)
	}
	n := searches.Load()
	if nextItem(t, s); searches.Load() != n {
		t.Error("a miss must not be searched again at once")
	}
}

func TestSlowLookupDoesNotBlockPage(t *testing.T) {
	s, _, _ := resolveServer(t, `["Animation"]`)
	s.resolveWait = 0
	if _, resolving := nextItem(t, s); !resolving {
		t.Skip("lookup finished at once")
	}
	for range 100 {
		if it, resolving := nextItem(t, s); !resolving {
			if it.Requested != "processing" {
				t.Fatalf("%+v", it)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("never finished")
}

// addSonarr gives the plugin a Sonarr whose lookup knows the series only
// under its native title, and whose library is empty.
func addSonarr(t *testing.T, s *server, lookup string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v3/series/lookup" {
			_, _ = w.Write([]byte(lookup))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(srv.Close)
	s.finish.sonarr = sonarr.NewClient(srv.URL, "k")
}

const woundTVDB = `[{"tvdbId":480173,"tmdbId":%ID%,"title":"Wound & Bandage: A Long Subtitle","year":2027,"firstAired":"2027-01-10T00:00:00Z","genres":["Animation"]}]`

func TestSonarrLookupGivesTMDB(t *testing.T) {
	s, _, searches := resolveServer(t, `["Animation"]`)
	addSonarr(t, s, strings.Replace(woundTVDB, "%ID%", "77", 1))
	it, _ := nextItem(t, s)
	if it.Target == nil || it.Target.TMDBID != 77 || it.Requested != "processing" || searches.Load() != 0 {
		t.Fatalf("%+v %+v, %d searches", it, it.Target, searches.Load())
	}
}

// TheTVDB lists it without a TMDB ID and TMDB does not know it: the page
// says so, and Sonarr is recognised by the TVDB ID all the same.
func TestUnlisted(t *testing.T) {
	s, store, _ := resolveServer(t, `["Animation"]`)
	s.silo = silo.NewClient(emptySilo(t), "k")
	addSonarr(t, s, strings.Replace(woundTVDB, "%ID%", "0", 1))
	it, resolving := nextItem(t, s)
	if resolving || it.Target != nil || it.Lookup != "unlisted" || !strings.Contains(string(store.m[matchStateKey]), `"tvdb_id":480173`) {
		t.Fatalf("%+v %v %s", it, resolving, store.m[matchStateKey])
	}
	s.res.series.list = map[int]sonarr.Series{480173: {TVDBID: 480173, Title: "Ganz anders", Monitored: true, Seasons: []sonarr.SeasonStats{{Number: 1, Monitored: true}}}}
	if it, _ = nextItem(t, s); it.Requested != "in_sonarr" {
		t.Errorf("%+v", it)
	}
}

// A fifth season whose earlier seasons no list knows is found through the
// first one, step by step.
func TestSequelFindsSeriesThroughChain(t *testing.T) {
	s, _, _ := resolveServer(t, `["Animation"]`)
	node := func(id int, title string, year int, prequel string) string {
		return fmt.Sprintf(`{"id":%d,"format":"ONA","title":{"romaji":%q},"startDate":{"year":%d,"month":1,"day":10},"relations":{"edges":[%s]}}`, id, title, year, prequel)
	}
	pre := func(id int) string {
		return fmt.Sprintf(`{"relationType":"PREQUEL","node":{"id":%d,"type":"ANIME","format":"ONA"}}`, id)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Variables struct {
				Season string
				IDs    []int
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		media := ""
		switch {
		case q.Variables.Season == "WINTER":
			media = node(5, "Etwas 5", 2027, pre(4))
		case len(q.Variables.IDs) == 1 && q.Variables.IDs[0] == 4:
			media = node(4, "Etwas 4", 2026, pre(1))
		case len(q.Variables.IDs) == 1 && q.Variables.IDs[0] == 1:
			media = node(1, "Wound & Bandage", 2027, "")
		}
		_, _ = w.Write([]byte(`{"data":{"Page":{"pageInfo":{"hasNextPage":false},"media":[` + media + `]}}}`))
	}))
	defer srv.Close()
	s.anilist.SetEndpoint(srv.URL)
	it, _ := nextItem(t, s)
	if it.Target == nil || *it.Target != (Target{MediaType: "series", TMDBID: 77, Guessed: true, Source: "prequel"}) {
		t.Fatalf("%+v %+v", it, it.Target)
	}
}

func TestBestDoubleEntry(t *testing.T) {
	double := []sonarr.Series{
		{TVDBID: 2, Title: "Wound & Bandage", FirstAired: "2027-01-10", Genres: []string{"Action"}},
		{TVDBID: 1, Title: "Wound & Bandage", FirstAired: "2027-01-10", Genres: []string{"Animation"}},
	}
	if i := best(wound(), double, seriesCandidate); i != 1 {
		t.Errorf("got %d", i)
	}
	double[0], double[1] = double[1], double[0]
	if i := best(wound(), double, seriesCandidate); i != 0 {
		t.Errorf("reversed: got %d", i)
	}
	double[1].Genres = []string{"Anime"}
	if i := best(wound(), double, seriesCandidate); i != -1 {
		t.Errorf("two animated: got %d", i)
	}
}

func TestProveSeason(t *testing.T) {
	dates := func(d ...string) titleState {
		st := titleState{seasons: map[int]seasonState{}}
		for i, v := range d {
			st.seasons[i+1] = seasonState{airDate: v}
		}
		return st
	}
	for name, c := range map[string]struct {
		title, start string
		guess        int
		st           titleState
		season       int
		proof        seasonProof
	}{
		"new season":                {"Spice and Wolf Season 2", "2027-01-14", 2, dates("2024-04-02", "2027-01-14"), 2, seasonProven},
		"guess unknown, date known": {"Cheat Skill 2nd Season", "2027-01-13", 0, dates("2023-04-07", "2027-01-13"), 2, seasonProven},
		"guess wrong, date right":   {"X", "2027-01-13", 4, dates("2023-04-07", "2027-01-13"), 2, seasonProven},
		"second half":               {"One Punch Man Season 3 Part 2", "2027-01-09", 4, dates("2015-10-05", "2019-04-10", "2025-10-12"), 3, seasonProven},
		"second cour":               {"Though I Am an Inept Villainess Cour 2", "2027-01-10", 2, dates("2026-07-12"), 1, seasonProven},
		"no such season":            {"Golden Kamuy: Saishuushou - Bousou Ressha-hen", "", 6, dates("2018-04-09", "2018-10-08", "2020-10-05", "2022-10-03", "2026-01-05"), 0, seasonMissing},
		"season not dated yet":      {"X 2", "2027-01-10", 2, dates("2025-01-01", ""), 2, seasonUnknown},
		"number is another season":  {"X", "2027-01-10", 2, dates("2020-01-01", "2022-01-01"), 0, seasonMissing},
		"nothing known":             {"X", "", 0, dates("2020-01-01"), 0, seasonUnknown},
	} {
		n, proof := proveSeason(&Item{Title: c.title, Start: c.start}, c.guess, c.st)
		if n != c.season || proof != c.proof {
			t.Errorf("%s: %d %d, want %d %d", name, n, proof, c.season, c.proof)
		}
	}
}

// TMDB keeps all of Shangri-La Frontier in one season, which began long ago.
func TestMergedSeason(t *testing.T) {
	var m anilist.Media
	if err := json.Unmarshal([]byte(`{"id":2,"format":"TV","relations":{"edges":[{"relationType":"PREQUEL","node":{"id":1,"type":"ANIME"}}]}}`), &m); err != nil {
		t.Fatal(err)
	}
	target := resolveTarget(m, map[int]mapping.Entry{1: {TMDBTV: 205050, TMDBSeason: 1, TVDBID: 7, TVDBSeason: 2}})
	it := &Item{Title: "Shangri-La Frontier Season 3", Start: "2027-01-10", Target: target}
	st := titleState{seasons: map[int]seasonState{1: {airDate: "2023-10-01"}}}
	if n, proof := proveSeason(it, target.Season, st); n != 1 || proof != seasonUnknown {
		t.Errorf("%d %d", n, proof)
	}
}

func TestSameHead(t *testing.T) {
	it := &Item{Title: "Mera×Death: Shinigami to Boku no Ijou na Koi", Start: "2027-01-05", Year: 2027}
	entry := func(title, date string, genres ...string) []sonarr.Series {
		return []sonarr.Series{{TVDBID: 1, Title: title, FirstAired: date, Genres: genres}}
	}
	const right = "Mera × Death: The Strange Love Between Me and the Reaper"
	for name, c := range map[string]struct {
		list []sonarr.Series
		want int
	}{
		"translated subtitle": {entry(right, "2027-01-05", "Animation"), 0},
		"another day":         {entry(right, "2027-01-06", "Animation"), -1},
		"not animated":        {entry(right, "2027-01-05", "Drama"), -1},
		"side story":          {entry("Mera × Death: Mini Anime", "2027-01-05", "Animation"), -1},
		"another title":       {entry("Love, Death: The Strange Love", "2027-01-05", "Animation"), -1},
	} {
		if i := best(it, c.list, seriesCandidate); i != c.want {
			t.Errorf("%s: %d", name, i)
		}
	}
}

func TestSonarrProof(t *testing.T) {
	it := &Item{AniListID: 9, Format: "TV", Start: "2027-01-09", tvdbID: 5, tvdbSeason: 4, tvdbGuess: true, InLibrary: true}
	p := proveEpisode(it, []sonarr.Episode{
		{Season: 0, AirDate: "2027-01-09", Monitored: true},
		{Season: 3, AirDate: "2025-10-12", Monitored: true, HasFile: true},
		{Season: 3, AirDate: "2027-01-10", Monitored: true},
	})
	if p.season != 3 || p.hasFile || !p.monitored {
		t.Fatalf("%+v", p)
	}
	series := map[int]sonarr.Series{5: {ID: 1, TVDBID: 5, Monitored: true, Seasons: []sonarr.SeasonStats{{Number: 3, Monitored: true, FileCount: 12}}}}
	applySonarr([]*Item{it}, series, map[int]sonarrProof{9: p})
	if it.Requested != "in_sonarr" {
		t.Errorf("%+v", it)
	}
}

// A sequel for which TMDB has no season: "unlisted" while it has no title of
// its own, and that title once it is listed.
func TestSpinOff(t *testing.T) {
	for _, listed := range []bool{false, true} {
		mux := http.NewServeMux()
		write := func(path, body string) {
			mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
		}
		mux.HandleFunc("/anilist", func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			media := ""
			if strings.Contains(string(b), `"WINTER"`) {
				media = `{"id":210073,"format":null,"title":{"romaji":"Golden Kamuy: Bousou Ressha-hen"},"startDate":{},"relations":{"edges":[{"relationType":"PREQUEL","node":{"id":166521,"type":"ANIME","format":"TV"}}]}}`
			}
			_, _ = w.Write([]byte(`{"data":{"Page":{"pageInfo":{},"media":[` + media + `]}}}`))
		})
		write("/mapping", `[{"anilist_id":166521,"themoviedb_id":{"tv":76757},"tvdb_id":338455,"season":{"tvdb":5,"tmdb":5}}]`)
		write("/api/v2/account/me", `{"id":"1"}`)
		write("/api/v2/profiles", `{"items":[{"id":"p1"}]}`)
		write("/api/v2/requests/mine", `{"items":[],"page":{}}`)
		var searches atomic.Int32
		mux.HandleFunc("/api/v2/requests/search", func(w http.ResponseWriter, r *http.Request) {
			searches.Add(1)
			res := ""
			switch {
			case r.URL.Query().Get("media_type") == "series":
				res = `{"media_type":"series","tmdb_id":76757,"title":"Golden Kamuy","year":2018,"release_date":"2018-04-09"}`
			case listed:
				res = `{"media_type":"movie","tmdb_id":88,"title":"Golden Kamuy: Bousou Ressha-hen"}`
			}
			_, _ = w.Write([]byte(`{"results":[` + res + `]}`))
		})
		write("/api/v2/requests/detail/series/76757", `{"availability":"available","genres":["Animation"],"seasons":[{"season_number":5,"air_date":"2026-01-05","availability":"available"}]}`)
		write("/api/v2/requests/detail/movie/88", `{"availability":"missing","genres":["Animation"]}`)
		srv := httptest.NewServer(mux)
		s := newServer()
		s.anilist.SetEndpoint(srv.URL + "/anilist")
		s.mapping.SetURL(srv.URL + "/mapping")
		s.now = func() time.Time { return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC) }
		value, _ := structpb.NewStruct(map[string]any{"api_key": "sa_test", "base_url": srv.URL})
		_ = s.configure(context.Background(), []*pluginv1.ConfigEntry{{Key: "silo", Value: value}})
		it, resolving := nextItem(t, s)
		if resolving || it.Target == nil {
			t.Fatalf("listed %v: %+v resolving %v", listed, it, resolving)
		}
		if !listed && (it.Lookup != "unlisted" || it.Target.TMDBID != 76757) {
			t.Errorf("not listed: %+v %+v", it, it.Target)
		}
		if !listed {
			clock := s.now()
			first := searches.Load()
			s.now = func() time.Time { return clock.Add(time.Hour) }
			nextItem(t, s)
			if n := searches.Load(); n != first {
				t.Errorf("searched again after an hour: %d -> %d", first, n)
			}
			s.now = func() time.Time { return clock.Add(13 * time.Hour) }
			nextItem(t, s)
			if n := searches.Load(); n == first {
				t.Error("not searched again after 13 hours")
			}
		}
		if listed && (it.Lookup != "" || it.Target.TMDBID != 88 || it.Target.MediaType != "movie" || it.InLibrary) {
			t.Errorf("listed: %+v %+v", it, it.Target)
		}
		srv.Close()
	}
}

func emptySilo(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/account/me":
			_, _ = w.Write([]byte(`{"id":"1"}`))
		case "/api/v2/profiles":
			_, _ = w.Write([]byte(`{"items":[{"id":"p1"}]}`))
		default:
			if strings.HasSuffix(r.URL.Path, "/search") {
				_, _ = w.Write([]byte(`{"results":[],"page":1}`))
				return
			}
			_, _ = w.Write([]byte(`{"items":[],"page":{}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}
