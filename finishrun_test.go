package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Maomao63/silo-plugin-anime-season-manager/anilist"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtimehost"
	"google.golang.org/protobuf/types/known/structpb"
)

// finishFixture fakes AniList, the mapping list, Sonarr, Silo and the host.
type finishFixture struct {
	mu sync.Mutex
	// AniList: season key ("FALL 2026") -> media JSON objects.
	seasons map[string][]string
	// Sonarr season 1 of TVDB 400: files / total.
	have, total int
	sonarrDown  bool
	sonarrEmpty bool
	onPut       func() // called after a PUT
	// Silo collections: id -> name and items.
	colNames  map[string]string
	colItems  map[string]map[string]bool
	nextColID int
	calls     []string // POST/PUT/DELETE calls
	// host
	anilistURL string
	presence   map[string]string // TMDB id -> MediaID
	state      map[string][]byte
	hostHits   int
}

func (f *finishFixture) ReadInstanceState(_ context.Context, key string) ([]byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.state[key]
	return v, ok, nil
}

func (f *finishFixture) WriteInstanceState(ctx context.Context, key string, v []byte) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state[key] = v
	return nil
}

func (f *finishFixture) CheckMediaPresence(_ context.Context, provider, mediaType string, ids []string) (map[string]runtimehost.MediaPresence, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hostHits++
	if len(ids) > 100 {
		return nil, fmt.Errorf("ids: too many (%d), max 100", len(ids))
	}
	out := map[string]runtimehost.MediaPresence{}
	for _, id := range ids {
		if mid, ok := f.presence[id]; ok && provider == "tmdb" && mediaType == "tv" {
			out[id] = runtimehost.MediaPresence{ExternalID: id, MediaID: mid}
		}
	}
	return out, nil
}

func (f *finishFixture) mutations() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// goblin is a finished anime of the fall 2026 season, TVDB 400 season 1.
const goblin = `{"id":100,"format":"TV","status":"FINISHED","episodes":%d,"title":{"romaji":"Goblin"},"endDate":{"year":%d,"month":%d,"day":21}}`

func newFinishFixture(t *testing.T, now time.Time) (*server, *finishFixture) {
	t.Helper()
	f := &finishFixture{
		seasons:  map[string][]string{"FALL 2026": {fmt.Sprintf(goblin, 12, 2026, 12)}},
		have:     12,
		total:    12,
		colNames: map[string]string{},
		colItems: map[string]map[string]bool{},
		presence: map[string]string{"500": "m-goblin"},
		state:    map[string][]byte{},
	}
	anilistSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Variables map[string]any `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		defer f.mu.Unlock()
		var list []string
		if ids, ok := body.Variables["ids"].([]any); ok {
			for _, all := range f.seasons {
				for _, m := range all {
					for _, id := range ids {
						if strings.Contains(m, fmt.Sprintf(`"id":%v,`, id)) {
							list = append(list, m)
						}
					}
				}
			}
		} else {
			list = f.seasons[fmt.Sprintf("%v %v", body.Variables["season"], body.Variables["year"])]
		}
		_, _ = fmt.Fprintf(w, `{"data":{"Page":{"pageInfo":{"hasNextPage":false},"media":[%s]}}}`, strings.Join(list, ","))
	}))
	t.Cleanup(anilistSrv.Close)
	f.anilistURL = anilistSrv.URL
	mappingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"anilist_id":100,"tvdb_id":400,"themoviedb_id":{"tv":500},"season":{"tvdb":1,"tmdb":1}}]`))
	}))
	t.Cleanup(mappingSrv.Close)
	sonarrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.sonarrDown {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if f.sonarrEmpty {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		_, _ = fmt.Fprintf(w, `[{"id":1,"tvdbId":400,"title":"Goblin","seasons":[{"seasonNumber":1,"statistics":{"episodeFileCount":%d,"totalEpisodeCount":%d}}]}]`, f.have, f.total)
	}))
	t.Cleanup(sonarrSrv.Close)
	siloSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Method != http.MethodGet {
			f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v2/"), "/")
		switch {
		case r.URL.Path == "/api/v2/account/me":
			_, _ = w.Write([]byte(`{"id":"1","username":"alice","role":"admin"}`))
		case r.URL.Path == "/api/v2/profiles":
			_, _ = w.Write([]byte(`{"items":[{"id":"p1","name":"Alice"}]}`))
		case r.URL.Path == "/api/v2/collections" && r.Method == http.MethodGet:
			var items []string
			for id, name := range f.colNames {
				items = append(items, fmt.Sprintf(`{"id":%q,"name":%q,"collection_type":"manual","profile_id":"p1"}`, id, name))
			}
			_, _ = fmt.Fprintf(w, `{"groups":[],"items":[%s]}`, strings.Join(items, ","))
		case r.URL.Path == "/api/v2/collections" && r.Method == http.MethodPost:
			var body map[string]string
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			f.nextColID++
			id := fmt.Sprintf("c%d", f.nextColID)
			f.colNames[id], f.colItems[id] = body["name"], map[string]bool{}
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"id":%q,"name":%q,"collection_type":"manual","profile_id":"p1"}`, id, body["name"])
		case len(parts) >= 3 && parts[0] == "collections" && parts[2] == "items":
			items, ok := f.colItems[parts[1]]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			switch {
			case len(parts) == 3:
				var list []string
				for id := range items {
					list = append(list, fmt.Sprintf(`{"media_item_id":%q}`, id))
				}
				_, _ = fmt.Fprintf(w, `{"items":[%s],"page":{"has_more":false}}`, strings.Join(list, ","))
			case r.Method == http.MethodPut:
				items[parts[3]] = true
				w.WriteHeader(http.StatusNoContent)
				if f.onPut != nil {
					f.onPut()
				}
			case r.Method == http.MethodDelete:
				delete(items, parts[3])
				w.WriteHeader(http.StatusNoContent)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(siloSrv.Close)

	s := newServer()
	s.anilist.SetEndpoint(anilistSrv.URL)
	s.mapping.SetURL(mappingSrv.URL)
	s.now = func() time.Time { return now }
	s.host = func() presenceChecker { return f }
	s.state = func() stateStore { return f }
	siloCfg, _ := structpb.NewStruct(map[string]any{"api_key": "sa_test", "base_url": siloSrv.URL})
	finishCfg, _ := structpb.NewStruct(map[string]any{"enabled": true, "sonarr_url": sonarrSrv.URL, "sonarr_api_key": "sk"})
	if err := s.configure(context.Background(), []*pluginv1.ConfigEntry{{Key: "silo", Value: siloCfg}, {Key: "finish", Value: finishCfg}}); err != nil {
		t.Fatal(err)
	}
	return s, f
}

var dec21 = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

func mustRun(t *testing.T, s *server) RunSummary {
	t.Helper()
	sum, err := s.runFinish(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

func TestRunAddsFinished(t *testing.T) {
	s, f := newFinishFixture(t, dec21)
	sum := mustRun(t, s)
	if sum.Added != 1 || sum.Checked != 1 {
		t.Fatalf("summary = %+v", sum)
	}
	if f.colNames["c1"] != "Fall 2026-Finish" || !f.colItems["c1"]["m-goblin"] {
		t.Fatalf("collections = %v %v", f.colNames, f.colItems)
	}
	// A second run changes nothing.
	if sum := mustRun(t, s); sum.Added != 0 || sum.Removed != 0 || len(f.mutations()) != 2 {
		t.Fatalf("second run = %+v calls = %v", sum, f.mutations())
	}
}

func TestRunRemovesWhenCountGrows(t *testing.T) {
	s, f := newFinishFixture(t, dec21)
	mustRun(t, s)
	f.mu.Lock()
	f.total = 13
	f.mu.Unlock()
	if sum := mustRun(t, s); sum.Removed != 1 || f.colItems["c1"]["m-goblin"] {
		t.Fatalf("summary = %+v items = %v", sum, f.colItems)
	}
}

func TestRunSonarrDownChangesNothing(t *testing.T) {
	s, f := newFinishFixture(t, dec21)
	mustRun(t, s)
	before := string(f.state[finishStateKey])
	f.mu.Lock()
	f.sonarrDown = true
	f.calls = nil
	f.mu.Unlock()
	if _, err := s.runFinish(context.Background()); err == nil {
		t.Fatal("want error when Sonarr is down")
	}
	if calls := f.mutations(); len(calls) != 0 || string(f.state[finishStateKey]) != before || !f.colItems["c1"]["m-goblin"] {
		t.Fatalf("calls = %v", calls)
	}
}

func TestRunRespectsUserRemoval(t *testing.T) {
	s, f := newFinishFixture(t, dec21)
	mustRun(t, s)
	f.mu.Lock()
	delete(f.colItems["c1"], "m-goblin") // user takes it out
	f.mu.Unlock()
	if sum := mustRun(t, s); sum.Added != 0 || f.colItems["c1"]["m-goblin"] {
		t.Fatalf("re-added after user removal: %+v", sum)
	}
	if sum := mustRun(t, s); sum.Added != 0 {
		t.Fatalf("re-added on third run: %+v", sum)
	}
	// Sonarr and AniList now count 13 and all are there: back in.
	f.mu.Lock()
	f.have, f.total = 13, 13
	f.seasons["FALL 2026"] = []string{fmt.Sprintf(goblin, 13, 2026, 12)}
	f.mu.Unlock()
	if sum := mustRun(t, s); sum.Added != 1 || !f.colItems["c1"]["m-goblin"] {
		t.Fatalf("not re-added after count change: %+v", sum)
	}
}

// The user deletes a Finish collection when done with it: it stays deleted.
func TestRunDeletedCollectionStaysDeleted(t *testing.T) {
	s, f := newFinishFixture(t, dec21)
	mustRun(t, s)
	f.mu.Lock()
	delete(f.colNames, "c1")
	delete(f.colItems, "c1")
	f.calls = nil
	f.mu.Unlock()
	for i := 0; i < 2; i++ {
		if sum := mustRun(t, s); sum.Added != 0 || len(f.colNames) != 0 || len(f.mutations()) != 0 {
			t.Fatalf("run %d: summary = %+v cols = %v calls = %v", i, sum, f.colNames, f.mutations())
		}
	}
}

func TestRunSkipsNotInCatalog(t *testing.T) {
	s, f := newFinishFixture(t, dec21)
	f.presence = map[string]string{}
	if sum := mustRun(t, s); sum.Skipped != 1 || sum.Added != 0 || len(f.mutations()) != 0 {
		t.Fatalf("summary = %+v calls = %v", sum, f.mutations())
	}
}

func TestRunTwoSeasonAnime(t *testing.T) {
	feb := time.Date(2027, 2, 21, 12, 0, 0, 0, time.UTC)
	s, f := newFinishFixture(t, feb)
	f.seasons["FALL 2026"] = []string{fmt.Sprintf(goblin, 24, 2027, 2)} // started in fall, ended in February
	f.have, f.total = 24, 24
	if sum := mustRun(t, s); sum.Added != 1 || f.colNames["c1"] != "Winter 2027-Finish" {
		t.Fatalf("summary = %+v cols = %v", sum, f.colNames)
	}
}

func TestRunDisabled(t *testing.T) {
	s, f := newFinishFixture(t, dec21)
	off, _ := structpb.NewStruct(map[string]any{"enabled": false})
	siloCfg, _ := structpb.NewStruct(map[string]any{"api_key": "sa_test"})
	if err := s.configure(context.Background(), []*pluginv1.ConfigEntry{{Key: "silo", Value: siloCfg}, {Key: "finish", Value: off}}); err != nil {
		t.Fatal(err)
	}
	if _, err := (scheduledTask{s: s}).Run(context.Background(), &pluginv1.RunScheduledTaskRequest{}); err != nil {
		t.Fatal(err)
	}
	if f.hostHits != 0 || len(f.mutations()) != 0 {
		t.Fatal("disabled run touched something")
	}
}

func TestSeasonPageDisabled(t *testing.T) {
	s, _ := testServer(t)
	var hits int
	counting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte(`{"data":{"Page":{"pageInfo":{"hasNextPage":false},"media":[]}}}`))
	}))
	defer counting.Close()
	s.anilist.SetEndpoint(counting.URL)
	siloCfg, _ := structpb.NewStruct(map[string]any{"api_key": "sa_test", "season_page_enabled": false})
	if err := s.configure(context.Background(), []*pluginv1.ConfigEntry{{Key: "silo", Value: siloCfg}}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	r, _ := s.Handle(ctx, &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/api/seasons", Headers: viewerHeaders("p1")})
	if r.GetStatusCode() != http.StatusOK || !strings.Contains(string(r.GetBody()), `"disabled":true`) || hits != 0 {
		t.Fatalf("seasons: %d %s hits=%d", r.GetStatusCode(), r.GetBody(), hits)
	}
	h := viewerHeaders("p1")
	h["Content-Type"] = "application/json"
	r, _ = s.Handle(ctx, &pluginv1.HandleHTTPRequest{Method: "POST", Path: "/api/request", Headers: h,
		Body: []byte(`{"media_type":"series","tmdb_id":240411,"title":"X","seasons":[1]}`)})
	if r.GetStatusCode() != http.StatusForbidden {
		t.Fatalf("request while disabled: %d", r.GetStatusCode())
	}
}

func TestFinishRunRoute(t *testing.T) {
	s, f := newFinishFixture(t, dec21)
	ctx := context.Background()
	post := func(user string) *pluginv1.HandleHTTPResponse {
		h := viewerHeaders("p1")
		h["X-Silo-User-Id"] = user
		r, err := s.Handle(ctx, &pluginv1.HandleHTTPRequest{Method: "POST", Path: "/api/finish-run", Headers: h})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := post("2"); r.GetStatusCode() != http.StatusForbidden {
		t.Fatalf("other account: %d", r.GetStatusCode())
	}
	r := post("1")
	var sum RunSummary
	if r.GetStatusCode() != http.StatusOK || json.Unmarshal(r.GetBody(), &sum) != nil || sum.Added != 1 {
		t.Fatalf("run: %d %s", r.GetStatusCode(), r.GetBody())
	}
	if !f.colItems["c1"]["m-goblin"] {
		t.Fatal("not added")
	}
	// The seasons answer tells the page that Finish is on.
	sr, _ := s.Handle(ctx, &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/api/seasons", Headers: viewerHeaders("p1")})
	if !strings.Contains(string(sr.GetBody()), `"finish_enabled":true`) {
		t.Fatalf("seasons without finish_enabled: %s", sr.GetBody())
	}
	off, _ := structpb.NewStruct(map[string]any{"enabled": false})
	siloCfg, _ := structpb.NewStruct(map[string]any{"api_key": "sa_test"})
	_ = s.configure(ctx, []*pluginv1.ConfigEntry{{Key: "silo", Value: siloCfg}, {Key: "finish", Value: off}})
	if r := post("1"); r.GetStatusCode() != http.StatusConflict {
		t.Fatalf("disabled: %d", r.GetStatusCode())
	}
}

func TestRunRetiresOldEntries(t *testing.T) {
	s, f := newFinishFixture(t, dec21)
	mustRun(t, s)
	// Spring 2027: a sequel put its episodes into Sonarr season 1 (12 of 24).
	s.now = func() time.Time { return time.Date(2027, 5, 10, 12, 0, 0, 0, time.UTC) }
	f.mu.Lock()
	f.total = 24
	f.mu.Unlock()
	if sum := mustRun(t, s); sum.Removed != 0 || !f.colItems["c1"]["m-goblin"] {
		t.Fatalf("old season touched: %+v", sum)
	}
	if strings.Contains(string(f.state[finishStateKey]), `"100"`) {
		t.Fatalf("entry not retired: %s", f.state[finishStateKey])
	}
}

func TestRunPreviousSeasonFinished(t *testing.T) {
	s, f := newFinishFixture(t, time.Date(2027, 1, 5, 12, 0, 0, 0, time.UTC))
	if sum := mustRun(t, s); sum.Added != 1 || f.colNames["c1"] != "Fall 2026-Finish" {
		t.Fatalf("summary = %+v cols = %v", sum, f.colNames)
	}
}

func TestRunSavesStateAfterCancel(t *testing.T) {
	s, f := newFinishFixture(t, dec21)
	ctx, cancel := context.WithCancel(context.Background())
	f.onPut = cancel
	_, _ = s.runFinish(ctx)
	if !strings.Contains(string(f.state[finishStateKey]), "m-goblin") {
		t.Fatalf("state not saved after cancel: %q", f.state[finishStateKey])
	}
	// Next run adopts the title (it did reach the collection) and still
	// manages it: 12 -> 13 takes it out.
	f.onPut = nil
	if sum := mustRun(t, s); sum.Added != 0 || len(f.colNames) != 1 {
		t.Fatalf("after cancel: %+v cols = %v", sum, f.colNames)
	}
	f.mu.Lock()
	f.total = 13
	f.mu.Unlock()
	if sum := mustRun(t, s); sum.Removed != 1 {
		t.Fatalf("adopted title not managed: %+v", sum)
	}
}

func TestRunKeepsUserRemovalWhenTemporarilyIncomplete(t *testing.T) {
	s, f := newFinishFixture(t, dec21)
	mustRun(t, s)
	f.mu.Lock()
	delete(f.colItems["c1"], "m-goblin")
	f.mu.Unlock()
	mustRun(t, s)
	f.mu.Lock()
	f.have = 11 // a file is being replaced
	f.mu.Unlock()
	mustRun(t, s)
	f.mu.Lock()
	f.have = 12
	f.mu.Unlock()
	if sum := mustRun(t, s); sum.Added != 0 || f.colItems["c1"]["m-goblin"] {
		t.Fatalf("re-added after temporary gap: %+v", sum)
	}
}

func TestRunEmptySonarrAborts(t *testing.T) {
	s, f := newFinishFixture(t, dec21)
	mustRun(t, s)
	f.mu.Lock()
	f.sonarrEmpty = true
	f.calls = nil
	f.mu.Unlock()
	if _, err := s.runFinish(context.Background()); err == nil {
		t.Fatal("want error for an empty Sonarr list")
	}
	if len(f.mutations()) != 0 || !f.colItems["c1"]["m-goblin"] {
		t.Fatalf("changed: %v", f.mutations())
	}
}

func TestRunBusy(t *testing.T) {
	s, _ := newFinishFixture(t, dec21)
	s.finishMu.Lock()
	defer s.finishMu.Unlock()
	if _, err := s.runFinish(context.Background()); !errors.Is(err, errFinishBusy) {
		t.Fatalf("err = %v", err)
	}
	r, _ := s.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "POST", Path: "/api/finish-run", Headers: viewerHeaders("p1")})
	if r.GetStatusCode() != http.StatusConflict {
		t.Fatalf("busy route: %d %s", r.GetStatusCode(), r.GetBody())
	}
}

func TestRunManyCandidates(t *testing.T) {
	s, f := newFinishFixture(t, dec21)
	var many []string
	var mapping []string
	for i := 1; i <= 130; i++ {
		id := 1000 + i
		many = append(many, fmt.Sprintf(`{"id":%d,"format":"TV","status":"RELEASING","episodes":12}`, id))
		mapping = append(mapping, fmt.Sprintf(`{"anilist_id":%d,"tvdb_id":400,"themoviedb_id":{"tv":%d},"season":{"tvdb":1}}`, id, 5000+i))
	}
	f.seasons["FALL 2026"] = append(f.seasons["FALL 2026"], many...)
	mappingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `[{"anilist_id":100,"tvdb_id":400,"themoviedb_id":{"tv":500},"season":{"tvdb":1,"tmdb":1}},%s]`, strings.Join(mapping, ","))
	}))
	defer mappingSrv.Close()
	s.mapping.SetURL(mappingSrv.URL)
	if sum := mustRun(t, s); sum.Added != 1 {
		t.Fatalf("summary = %+v", sum)
	}
}

func TestRunMovesEarlyFinaleToPreviousSeason(t *testing.T) {
	s, f := newFinishFixture(t, dec21)
	mustRun(t, s) // ends Dec 21: fall
	// AniList corrects the end date to Oct 1: the title belongs to summer.
	f.mu.Lock()
	f.seasons["FALL 2026"] = []string{strings.Replace(fmt.Sprintf(goblin, 12, 2026, 10), `"day":21`, `"day":1`, 1)}
	f.mu.Unlock()
	s.anilist = anilist.NewClient("test") // no cached answer from the first run
	s.anilist.SetEndpoint(f.anilistURL)
	sum := mustRun(t, s)
	var summer string
	for id, name := range f.colNames {
		if name == "Summer 2026-Finish" {
			summer = id
		}
	}
	if summer == "" || !f.colItems[summer]["m-goblin"] || f.colItems["c1"]["m-goblin"] {
		t.Fatalf("not moved: %+v cols = %v items = %v", sum, f.colNames, f.colItems)
	}
	if sum := mustRun(t, s); sum.Added != 0 || sum.Removed != 0 {
		t.Fatalf("moved again: %+v", sum)
	}
}

// Collections made before 0.8.0 have German names and keep them.
func TestGermanCollectionNames(t *testing.T) {
	cur := anilist.Season{Name: "FALL", Year: 2026}
	for _, c := range []struct {
		state finishState
		want  string
	}{
		{finishState{}, "Fall 2026-Finish"},
		{finishState{Collections: map[string]string{"Winter 2026-Finish": "c1"}}, "Fall 2026-Finish"},
		{finishState{Collections: map[string]string{"Sommer 2026-Finish": "c1"}}, "Herbst 2026-Finish"},
		{finishState{Deleted: map[string]bool{"Herbst 2026-Finish": true}}, "Herbst 2026-Finish"},
	} {
		run := &finishRun{state: &c.state, german: c.state.germanNames()}
		if got := run.finishName(anilist.Media{ID: 1}, cur); got != c.want {
			t.Errorf("%+v: %q, want %q", c.state, got, c.want)
		}
	}
}
