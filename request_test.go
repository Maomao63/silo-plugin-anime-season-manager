package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Maomao63/silo-plugin-anime-season-manager/silo"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

// requestFixture is a Silo, an AniList and a Sonarr whose answers a test sets.
type requestFixture struct {
	mu          sync.Mutex
	detail      string // Silo's detail document of TMDB title 77
	answer      string // Silo's answer to a request
	mine        string // the account's requests
	library     string // Sonarr's series
	lookup      string // Sonarr's search
	addCode     int
	addBody     string
	creates     []string // bodies Silo got
	adds        []string // bodies Sonarr got
	episodes    string   // Sonarr's episodes of series 9
	seasonReads int      // calls to AniList
	byID        bool     // AniList also answers for single titles
	mineReads   int
	searches    int      // Silo's, by title
	reads       int      // how often they were read
	updates     []string // changed series Sonarr got
	putCode     int
	commands    []string // searches Sonarr got
	commandCode int
	media       string        // AniList's titles of the next season
	mapping     string        // the community list
	episodeOff  []string      // single episodes switched off
	hold        chan struct{} // when set, Silo's answer waits for it
}

const (
	meraDetail = `{"title":"Mera × Death","original_title":"メラ×デス 死神と僕の異常な恋","first_air_date":"2027-01-05","availability":"missing","genres":%GENRES%,"tvdb_id":%TVDB%,
		"request":{"requestable":true},"seasons":[{"season_number":1,"availability":"missing","requested":false,"air_date":"2027-01-05"}]}`
	meraLookup = `[
		{"tvdbId":384432,"tmdbId":113330,"title":"Manner of Death","year":2020,"firstAired":"2020-11-30T00:00:00Z","genres":["Crime"],"seasons":[{"seasonNumber":1}]},
		{"tvdbId":486194,"tmdbId":0,"title":"Mera × Death: The Strange Love Between Me and the Reaper","titleSlug":"486194","year":2027,"firstAired":"2027-01-05T00:00:00Z","genres":["Animation"],"images":[{"coverType":"poster"}],
		 "seasons":[{"seasonNumber":0,"monitored":true},{"seasonNumber":1,"monitored":true}]}]`
	meraBody = `{"media_type":"series","tmdb_id":77,"anilist_id":5,"title":"Mera × Death","year":2027,"seasons":[1]}`
)

func detailDoc(genres, tvdb string) string {
	return strings.NewReplacer("%GENRES%", genres, "%TVDB%", tvdb).Replace(meraDetail)
}

func requestServer(t *testing.T, add map[string]any) (*server, *requestFixture) {
	t.Helper()
	f := &requestFixture{
		detail:      detailDoc(`[]`, `null`),
		answer:      `{"id":"1","state":"processing","outcome":"active","is_anime":true}`,
		mine:        `{"items":[],"page":{}}`,
		library:     `[]`,
		lookup:      meraLookup,
		addCode:     http.StatusCreated,
		putCode:     http.StatusAccepted,
		commandCode: http.StatusCreated,
		episodes:    `[]`,
		media:       `{"id":5,"format":"TV","title":{"romaji":"Mera×Death: Shinigami to Boku no Ijou na Koi","native":"メラ×デス 死神と僕の異常な恋"},"synonyms":["Mera × Death: The Strange Love Between Me and the Reaper"],"startDate":{"year":2027,"month":1,"day":5}}`,
		mapping:     `[{"anilist_id":1,"mal_id":1}]`,
		addBody:     `{"id":9,"tvdbId":486194,"title":"Mera × Death: The Strange Love Between Me and the Reaper","titleSlug":"486194"}`,
	}
	siloSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.URL.Path == "/anilist":
			media := ""
			if strings.Contains(string(body), `"WINTER"`) || f.byID && strings.Contains(string(body), `"ids"`) {
				media = f.media
			}
			f.seasonReads++
			_, _ = w.Write([]byte(`{"data":{"Page":{"pageInfo":{"hasNextPage":false},"media":[` + media + `]}}}`))
		case r.URL.Path == "/mapping":
			_, _ = w.Write([]byte(f.mapping))
		case r.URL.Path == "/api/v2/account/me":
			_, _ = w.Write([]byte(`{"id":"1"}`))
		case r.URL.Path == "/api/v2/profiles":
			_, _ = w.Write([]byte(`{"items":[{"id":"p1"}]}`))
		case r.URL.Path == "/api/v2/requests/mine":
			f.mineReads++
			_, _ = w.Write([]byte(f.mine))
		case r.URL.Path == "/api/v2/requests/search":
			f.searches++
			_, _ = w.Write([]byte(`{"results":[{"media_type":"series","tmdb_id":77,"title":"Mera × Death","year":2027,"release_date":"2027-01-05"}]}`))
		case strings.HasPrefix(r.URL.Path, "/api/v2/requests/detail/series/"):
			if f.detail == "" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(f.detail))
		case r.URL.Path == "/api/v2/requests" && r.Method == http.MethodPost:
			if f.hold != nil {
				<-f.hold
			}
			f.creates = append(f.creates, string(body))
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(f.answer))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(siloSrv.Close)
	arrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v3/series":
			_, _ = w.Write([]byte(f.library))
		case "GET /api/v3/series/lookup":
			if f.lookup == "" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(f.lookup))
		case "GET /api/v3/series/9":
			var list []json.RawMessage
			_ = json.Unmarshal([]byte(f.library), &list)
			_, _ = w.Write(list[0])
		case "GET /api/v3/episode":
			f.reads++
			_, _ = w.Write([]byte(f.episodes))
		case "PUT /api/v3/series/9":
			f.updates = append(f.updates, string(body))
			w.WriteHeader(f.putCode)
		case "PUT /api/v3/episode/monitor":
			f.episodeOff = append(f.episodeOff, string(body))
			w.WriteHeader(http.StatusAccepted)
		case "POST /api/v3/command":
			f.commands = append(f.commands, string(body))
			w.WriteHeader(f.commandCode)
		case "GET /api/v3/qualityprofile":
			_, _ = w.Write([]byte(`[{"id":20,"name":"Anime HD"},{"id":22,"name":"Anime Japanese"}]`))
		case "GET /api/v3/rootfolder":
			_, _ = w.Write([]byte(`[{"id":5,"path":"/media/anime"}]`))
		case "POST /api/v3/series":
			f.adds = append(f.adds, string(body))
			w.WriteHeader(f.addCode)
			_, _ = w.Write([]byte(f.addBody))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(arrSrv.Close)

	s := newServer()
	s.anilist.SetEndpoint(siloSrv.URL + "/anilist")
	s.mapping.SetURL(siloSrv.URL + "/mapping")
	s.now = func() time.Time { return time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC) }
	s.host = func() presenceChecker { return fakeHost{} }
	store := &memStore{m: map[string][]byte{}}
	s.state = func() stateStore { return store }
	var entries []*pluginv1.ConfigEntry
	for key, fields := range map[string]map[string]any{
		"silo":       {"api_key": "sa_test", "base_url": siloSrv.URL},
		"finish":     {"sonarr_url": arrSrv.URL, "sonarr_api_key": "k"},
		"sonarr_add": add,
	} {
		value, err := structpb.NewStruct(fields)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, &pluginv1.ConfigEntry{Key: key, Value: value})
	}
	if err := s.configure(context.Background(), entries); err != nil {
		t.Fatal(err)
	}
	return s, f
}

var addOn = map[string]any{"enabled": true, "quality_profile": "anime hd"}

func call(t *testing.T, s *server, method, path, body string) (int, map[string]any) {
	t.Helper()
	h := viewerHeaders("p1")
	h["Content-Type"] = "application/json"
	req := &pluginv1.HandleHTTPRequest{Method: method, Path: path, Headers: h, Body: []byte(body)}
	if i := strings.IndexByte(path, '?'); i >= 0 {
		q := map[string]any{}
		for _, kv := range strings.Split(path[i+1:], "&") {
			k, v, _ := strings.Cut(kv, "=")
			q[k] = []any{v}
		}
		req.Query, _ = structpb.NewStruct(q)
	}
	r, err := s.Handle(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	_ = json.Unmarshal(r.GetBody(), &out)
	return int(r.GetStatusCode()), out
}

func (f *requestFixture) counts() (creates, adds int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.creates), len(f.adds)
}

// Silo knows it is anime, only the TheTVDB number is missing: the request
// stays with Silo and carries the number.
func TestMissingTVDBIDIsSentAlong(t *testing.T) {
	s, f := requestServer(t, nil) // needs no write access
	f.detail = detailDoc(`["Animation"]`, `null`)
	code, out := call(t, s, "POST", "/api/request", meraBody)
	if code != http.StatusCreated {
		t.Fatalf("%d %v", code, out)
	}
	if c, a := f.counts(); c != 1 || a != 0 || !strings.Contains(f.creates[0], `"tvdb_id":486194`) {
		t.Fatalf("silo %v, sonarr %v", f.creates, f.adds)
	}
}

func TestCompleteTitleGoesToSiloUnchanged(t *testing.T) {
	s, f := requestServer(t, nil)
	f.detail = detailDoc(`["Animation"]`, `486194`)
	if code, out := call(t, s, "POST", "/api/request", meraBody); code != http.StatusCreated {
		t.Fatalf("%d %v", code, out)
	}
	if c, a := f.counts(); c != 1 || a != 0 || strings.Contains(f.creates[0], "tvdb_id") || len(f.updates) != 0 {
		t.Fatalf("silo %v, sonarr %v %v", f.creates, f.adds, f.updates)
	}
}

// Without the setting nothing is ever written to Sonarr, and Silo does not
// get a number that would let it send the title to the wrong Sonarr.
func TestAddSwitchedOff(t *testing.T) {
	s, f := requestServer(t, nil)
	if code, out := call(t, s, "POST", "/api/request", meraBody); code != http.StatusCreated {
		t.Fatalf("%d %v", code, out)
	}
	if c, a := f.counts(); c != 1 || a != 0 || strings.Contains(f.creates[0], "tvdb_id") {
		t.Fatalf("silo %v, sonarr %v", f.creates, f.adds)
	}
}

// refused checks that nothing was sent anywhere and returns the message.
func refused(t *testing.T, s *server, f *requestFixture, body string) (string, map[string]any) {
	t.Helper()
	code, out := call(t, s, "POST", "/api/request", body)
	msg, _ := out["error"].(string)
	if c, a := f.counts(); code < 400 || msg == "" || c != 0 || a != 0 {
		t.Fatalf("%d %v, silo %v, sonarr %v", code, out, f.creates, f.adds)
	}
	return msg, out
}

// A 201 whose request has already failed is an error on the page.
func TestSiloFailureAfterCreated(t *testing.T) {
	s, f := requestServer(t, nil)
	f.detail = detailDoc(`["Animation"]`, `486194`)
	f.answer = `{"id":"1","state":"failed","outcome":"failed","is_anime":true,"last_error":"No TVDB ID found for this series."}`
	code, out := call(t, s, "POST", "/api/request", meraBody)
	if msg, _ := out["error"].(string); code != http.StatusBadGateway || msg == "" || out["detail"] != "No TVDB ID found for this series." {
		t.Fatalf("%d %v", code, out)
	}
}

func TestSiloDidNotTakeItForAnime(t *testing.T) {
	s, f := requestServer(t, nil)
	f.detail = detailDoc(`["Animation"]`, `486194`)
	f.answer = `{"id":"1","state":"processing","outcome":"active","is_anime":false}`
	code, out := call(t, s, "POST", "/api/request", meraBody)
	if warning, _ := out["warning"].(string); code != http.StatusCreated || !strings.Contains(warning, "anime") {
		t.Fatalf("%d %v", code, out)
	}
}

// The page learns the outcome of a request that took longer than its answer.
func TestSlowFailureIsReported(t *testing.T) {
	s, f := requestServer(t, nil)
	s.requestWait = 50 * time.Millisecond
	f.answer = `{"id":"1","state":"failed","outcome":"failed"}`
	// The held answer keeps the fixture's lock, so ask Silo for nothing else.
	hold := make(chan struct{})
	f.hold = hold
	code, out := call(t, s, "POST", "/api/request", meraBody)
	if code != http.StatusAccepted {
		t.Fatalf("%d %v", code, out)
	}
	const result = "/api/request-result?media_type=series&tmdb_id=77"
	if code, _ = call(t, s, "GET", result, ""); code != http.StatusAccepted {
		t.Fatalf("still running: %d", code)
	}
	if code, _ = call(t, s, "POST", "/api/request", meraBody); code != http.StatusConflict {
		t.Fatalf("second click: %d", code)
	}
	close(hold)
	for range 200 {
		if code, out = call(t, s, "GET", result, ""); code != http.StatusAccepted {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if code != http.StatusBadGateway || out["error"] == nil {
		t.Fatalf("%d %v", code, out)
	}
	if code, _ = call(t, s, "GET", "/api/request-result?media_type=series&tmdb_id=1", ""); code != http.StatusNotFound {
		t.Errorf("unknown request: %d", code)
	}
}

// A request that failed later is marked when the page is opened again.
func TestFailedRequestIsMarked(t *testing.T) {
	s, f := requestServer(t, nil)
	failed := `{"id":"1","media_type":"series","tmdb_id":77,"state":"failed","outcome":"failed","seasons":[1],"last_error":"no ID"}`
	f.mine = `{"items":[` + failed + `],"page":{}}`
	it, _ := nextItem(t, s)
	if it.Requested != "" || !it.RequestFailed || it.RequestError != "no ID" {
		t.Fatalf("%+v", it)
	}
	// Sonarr has it by now: the old failure no longer matters.
	s, f = requestServer(t, nil)
	f.mine = `{"items":[` + failed + `],"page":{}}`
	f.library = `[{"id":9,"tvdbId":486194,"title":"Mera × Death: The Strange Love Between Me and the Reaper","monitored":true,"firstAired":"2027-01-05T00:00:00Z","genres":["Animation"],"seasons":[{"seasonNumber":1,"monitored":true}]}]`
	if it, _ = nextItem(t, s); it.Requested != "in_sonarr" || it.RequestFailed {
		t.Fatalf("%+v", it)
	}
}

// The number is only sent along when the match is certain.
func TestUnclearNumberSendsNothing(t *testing.T) {
	other := `[{"tvdbId":1,"title":"Manner of Death","year":2020,"firstAired":"2020-11-30T00:00:00Z","seasons":[{"seasonNumber":1}]}]`
	twice := `[{"tvdbId":1,"title":"Mera × Death","firstAired":"2027-01-05T00:00:00Z","genres":["Animation"],"seasons":[{"seasonNumber":1}]},
		{"tvdbId":2,"title":"Mera × Death","firstAired":"2027-01-05T00:00:00Z","genres":["Animation"],"seasons":[{"seasonNumber":1}]}]`
	otherTMDB := strings.Replace(meraLookup, `"tvdbId":486194,"tmdbId":0`, `"tvdbId":486194,"tmdbId":78`, 1)
	for name, tc := range map[string]struct{ lookup, body string }{
		"nothing fits":     {other, meraBody},
		"two fit":          {twice, meraBody},
		"other TMDB title": {otherTMDB, meraBody},
		"no anime named":   {meraLookup, strings.Replace(meraBody, `"anilist_id":5`, `"anilist_id":6`, 1)},
		"Sonarr down":      {"", meraBody},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := requestServer(t, nil)
			f.detail, f.lookup = detailDoc(`["Animation"]`, `null`), tc.lookup
			refused(t, s, f, tc.body)
		})
	}
}

func status(t *testing.T, s *server, method, path string, headers map[string]string) int {
	t.Helper()
	r, err := s.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: method, Path: path, Headers: headers})
	if err != nil {
		t.Fatal(err)
	}
	return int(r.GetStatusCode())
}

// siloNothing is a Silo whose search finds nothing.
func siloNothing(t *testing.T) *silo.Client {
	t.Helper()
	return silo.NewClient(emptySilo(t), "sa_test")
}
