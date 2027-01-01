package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Maomao63/silo-plugin-anime-season-manager/sonarr"
)

const (
	meraDirect = `{"anilist_id":5,"tvdb_id":486194,"seasons":[1]}`
	// Series 9 has a finished first season; season 2 is off, 3 is on.
	meraLibrary = `[{"id":9,"tvdbId":486194,"title":"Mera × Death: The Strange Love Between Me and the Reaper","titleSlug":"486194","monitored":true,"qualityProfileId":22,"firstAired":"2027-01-05T00:00:00Z","genres":["Animation"],"seasons":[
		{"seasonNumber":0,"monitored":false},
		{"seasonNumber":1,"monitored":false,"statistics":{"episodeFileCount":0,"totalEpisodeCount":12}},
		{"seasonNumber":2,"monitored":true,"statistics":{"episodeFileCount":3,"totalEpisodeCount":12}}]}]`
)

func seasonsSent(t *testing.T, doc string) map[int]bool {
	t.Helper()
	var got struct {
		Seasons []struct {
			N int  `json:"seasonNumber"`
			M bool `json:"monitored"`
		} `json:"seasons"`
	}
	if err := json.Unmarshal([]byte(doc), &got); err != nil {
		t.Fatal(err)
	}
	out := map[int]bool{}
	for _, sn := range got.Seasons {
		out[sn.N] = sn.M
	}
	return out
}

// A series Sonarr does not have is added without asking Silo at all.
func TestDirectAdds(t *testing.T) {
	s, f := requestServer(t, addOn)
	f.detail = "" // Silo and TMDB know nothing about it
	code, out := call(t, s, "GET", "/api/series?anilist_id=5", "")
	series, _ := out["series"].(map[string]any)
	if code != http.StatusOK || series["tvdb_id"] != float64(486194) || series["in_sonarr"] != false || out["season"] != float64(1) || out["guessed"] != false {
		t.Fatalf("%d %v", code, out)
	}
	code, out = call(t, s, "POST", "/api/series", meraDirect)
	if code != http.StatusCreated || out["state"] != "in_sonarr" || !strings.HasSuffix(out["arr_url"].(string), "/series/486194") {
		t.Fatalf("%d %v", code, out)
	}
	if c, a := f.counts(); c != 0 || a != 1 {
		t.Fatalf("silo %v, sonarr %v", f.creates, f.adds)
	}
	var got struct {
		TVDBID           int    `json:"tvdbId"`
		QualityProfileID int    `json:"qualityProfileId"`
		RootFolderPath   string `json:"rootFolderPath"`
		SeriesType       string `json:"seriesType"`
		SeasonFolder     bool   `json:"seasonFolder"`
		Monitored        bool   `json:"monitored"`
		MonitorNewItems  string `json:"monitorNewItems"`
		AddOptions       struct {
			Monitor string `json:"monitor"`
			Search  bool   `json:"searchForMissingEpisodes"`
		} `json:"addOptions"`
	}
	if err := json.Unmarshal([]byte(f.adds[0]), &got); err != nil {
		t.Fatal(err)
	}
	if got.TVDBID != 486194 || got.QualityProfileID != 20 || got.RootFolderPath != "/media/anime" || got.SeriesType != "standard" ||
		!got.SeasonFolder || !got.Monitored || got.MonitorNewItems != "all" || got.AddOptions.Monitor != "skip" || !got.AddOptions.Search {
		t.Errorf("%+v", got)
	}
	if sn := seasonsSent(t, f.adds[0]); sn[0] || !sn[1] {
		t.Errorf("seasons %v", sn)
	}
}

func TestDirectWithoutSearch(t *testing.T) {
	s, f := requestServer(t, map[string]any{"enabled": true, "quality_profile": "Anime HD", "search": false})
	call(t, s, "POST", "/api/series", meraDirect)
	if len(f.adds) != 1 || !strings.Contains(f.adds[0], `"searchForMissingEpisodes":false`) {
		t.Fatalf("%v", f.adds)
	}
	s, f = requestServer(t, map[string]any{"enabled": true, "search": false})
	f.library = meraLibrary
	call(t, s, "POST", "/api/series", meraDirect)
	if len(f.updates) != 1 || len(f.commands) != 0 {
		t.Fatalf("%v %v", f.updates, f.commands)
	}
}

// A series Sonarr has: only the picked season is switched on and searched.
func TestDirectSwitchesSeasonOn(t *testing.T) {
	s, f := requestServer(t, map[string]any{"enabled": true}) // no profile needed for that
	f.library = meraLibrary
	code, out := call(t, s, "POST", "/api/series", meraDirect)
	if code != http.StatusCreated || out["state"] != "in_sonarr" || len(f.adds) != 0 || len(f.updates) != 1 {
		t.Fatalf("%d %v, adds %v, updates %v", code, out, f.adds, f.updates)
	}
	if sn := seasonsSent(t, f.updates[0]); sn[0] || !sn[1] || !sn[2] || !strings.Contains(f.updates[0], `"qualityProfileId":22`) || !strings.Contains(f.updates[0], `"monitorNewItems":"all"`) {
		t.Errorf("%s", f.updates[0])
	}
	if len(f.commands) != 1 || !strings.Contains(f.commands[0], `"SeasonSearch"`) || !strings.Contains(f.commands[0], `"seasonNumber":1`) || !strings.Contains(f.commands[0], `"seriesId":9`) {
		t.Errorf("search: %v", f.commands)
	}
}

// Switching an unmonitored series on must not wake its other seasons.
func TestDirectWakesOnlyThePickedSeason(t *testing.T) {
	s, f := requestServer(t, addOn)
	f.library = strings.Replace(meraLibrary, `"monitored":true,"qualityProfileId"`, `"monitored":false,"qualityProfileId"`, 1)
	call(t, s, "POST", "/api/series", meraDirect)
	if len(f.updates) != 1 {
		t.Fatal(f.updates)
	}
	if sn := seasonsSent(t, f.updates[0]); !sn[1] || sn[2] {
		t.Errorf("%v", sn)
	}
	var got struct {
		Monitored bool `json:"monitored"`
	}
	if _ = json.Unmarshal([]byte(f.updates[0]), &got); !got.Monitored {
		t.Error("series still off")
	}
}

func TestDirectRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		add  map[string]any
		body string
		set  func(*requestFixture)
	}{
		"switched off":     {nil, meraDirect, nil},
		"no season":        {addOn, `{"anilist_id":5,"tvdb_id":486194,"seasons":[]}`, nil},
		"specials":         {addOn, `{"anilist_id":5,"tvdb_id":486194,"seasons":[0]}`, nil},
		"unknown season":   {addOn, `{"anilist_id":5,"tvdb_id":486194,"seasons":[7]}`, nil},
		"season not there": {addOn, `{"anilist_id":5,"tvdb_id":486194,"seasons":[7]}`, func(f *requestFixture) { f.library = meraLibrary }},
		"already on":       {addOn, `{"anilist_id":5,"tvdb_id":486194,"seasons":[2]}`, func(f *requestFixture) { f.library = meraLibrary }},
		"not on the page":  {addOn, `{"anilist_id":6,"tvdb_id":486194,"seasons":[1]}`, nil},
		"unknown ID":       {addOn, `{"anilist_id":5,"tvdb_id":1,"seasons":[1]}`, nil},
		"no profile":       {map[string]any{"enabled": true}, meraDirect, nil},
		"unknown profile":  {map[string]any{"enabled": true, "quality_profile": "Nope"}, meraDirect, nil},
		"Sonarr down":      {addOn, meraDirect, func(f *requestFixture) { f.lookup = "" }},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := requestServer(t, tc.add)
			if tc.set != nil {
				tc.set(f)
			}
			code, out := call(t, s, "POST", "/api/series", tc.body)
			if code < 400 || out["error"] == nil || len(f.adds)+len(f.updates)+len(f.commands)+len(f.creates) != 0 {
				t.Errorf("%d %v: %v %v %v", code, out, f.adds, f.updates, f.commands)
			}
		})
	}
	s, _ := requestServer(t, addOn)
	h := viewerHeaders("p1")
	h["X-Silo-User-Id"] = "2"
	for _, path := range []string{"/api/series", "/api/series-search"} {
		if code := status(t, s, "GET", path, h); code != http.StatusForbidden {
			t.Errorf("%s for another account: %d", path, code)
		}
	}
}

func TestDirectSonarrErrors(t *testing.T) {
	s, f := requestServer(t, addOn)
	f.addCode, f.addBody = http.StatusBadRequest, `[{"propertyName":"Path","errorMessage":"Path is already configured"}]`
	if code, out := call(t, s, "POST", "/api/series", meraDirect); code != http.StatusBadGateway || out["detail"] != "Path is already configured" {
		t.Errorf("%d %v", code, out)
	}
	s, f = requestServer(t, addOn)
	f.library, f.putCode = meraLibrary, http.StatusInternalServerError
	if code, out := call(t, s, "POST", "/api/series", meraDirect); code != http.StatusBadGateway || len(f.commands) != 0 {
		t.Errorf("%d %v", code, out)
	}
	// The season is on; only the search did not start.
	s, f = requestServer(t, addOn)
	f.library, f.commandCode = meraLibrary, http.StatusInternalServerError
	if code, out := call(t, s, "POST", "/api/series", meraDirect); code != http.StatusCreated || out["warning"] == nil {
		t.Errorf("%d %v", code, out)
	}
}

// Without a certain match the page lets the user pick; the pick is remembered.
func TestDirectPickByHand(t *testing.T) {
	s, f := requestServer(t, addOn)
	f.lookup = `[{"tvdbId":486194,"title":"Something Else","titleSlug":"486194","year":2027,"overview":"Text","seasons":[{"seasonNumber":1},{"seasonNumber":2}]}]`
	code, out := call(t, s, "GET", "/api/series?anilist_id=5", "")
	if code != http.StatusOK || out["series"] != nil {
		t.Fatalf("%d %v", code, out)
	}
	code, out = call(t, s, "GET", "/api/series-search?q=something", "")
	if list, _ := out["results"].([]any); code != http.StatusOK || len(list) != 1 || list[0].(map[string]any)["title"] != "Something Else" {
		t.Fatalf("%d %v", code, out)
	}
	code, out = call(t, s, "GET", "/api/series?anilist_id=5&tvdb_id=486194", "")
	if series, _ := out["series"].(map[string]any); code != http.StatusOK || series == nil || out["season"] != float64(0) {
		t.Fatalf("%d %v", code, out)
	}
	if code, out = call(t, s, "POST", "/api/series", `{"anilist_id":5,"tvdb_id":486194,"seasons":[2]}`); code != http.StatusCreated {
		t.Fatalf("%d %v", code, out)
	}
	f.library = `[{"id":9,"tvdbId":486194,"title":"Something Else","titleSlug":"486194","monitored":true,"seasons":[{"seasonNumber":1,"monitored":false},{"seasonNumber":2,"monitored":true,"statistics":{"episodeFileCount":1,"totalEpisodeCount":12}}]}]`
	it, _ := nextItem(t, s)
	if !it.Direct || it.Requested != "in_sonarr" || it.Files != 1 || it.Total != 12 {
		t.Fatalf("%+v", it)
	}
}

// The card shows Sonarr's state, not what Silo or TMDB say.
func TestDirectState(t *testing.T) {
	on := strings.Replace(meraLibrary, `1,"monitored":false`, `1,"monitored":true`, 1)
	complete := strings.Replace(on, `"episodeFileCount":0`, `"episodeFileCount":12`, 1)
	for name, tc := range map[string]struct {
		library, requested string
		files, total       int
	}{
		"not there":     {`[]`, "", 0, 0},
		"season off":    {meraLibrary, "", 0, 12},
		"season on":     {on, "in_sonarr", 0, 12},
		"series off":    {strings.Replace(on, `"monitored":true,"qualityProfileId"`, `"monitored":false,"qualityProfileId"`, 1), "", 0, 12},
		"still growing": {complete, "in_sonarr", 12, 12},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := requestServer(t, addOn)
			f.library = tc.library
			// A request in Silo, failed or not, no longer matters.
			f.mine = `{"items":[{"id":"1","media_type":"series","tmdb_id":77,"state":"processing","outcome":"active","seasons":[1]}],"page":{}}`
			it, _ := nextItem(t, s)
			if !it.Direct || it.Requested != tc.requested || it.RequestFailed || it.Files != tc.files || it.Total != tc.total || it.Lookup != "" {
				t.Errorf("%+v", it)
			}
		})
	}
	// Finished on AniList and every episode there.
	items := []*Item{{AniListID: 1, Format: "TV", Status: "FINISHED", tvdbID: 4, tvdbSeason: 1}, {AniListID: 2, Format: "MOVIE"}}
	applyDirect(items, map[int]sonarr.Series{4: {ID: 1, TVDBID: 4, Monitored: true, Seasons: []sonarr.SeasonStats{{Number: 1, FileCount: 12, TotalCount: 12, Monitored: true}}}}, nil)
	if items[0].Requested != "available" || items[1].Direct {
		t.Errorf("%+v %+v", items[0], items[1])
	}
}

// A title TMDB does not list can be requested once TheTVDB lists it.
func TestDirectNeedsNoTMDB(t *testing.T) {
	s, _ := requestServer(t, addOn)
	s.silo = siloNothing(t)
	it, _ := nextItem(t, s)
	if !it.Direct || it.Target != nil || it.Lookup != "" {
		t.Fatalf("%+v", it)
	}
}

// Films stay with Silo; without the setting everything does.
func TestSiloKeepsTheRest(t *testing.T) {
	s, f := requestServer(t, addOn)
	if code, _ := call(t, s, "POST", "/api/request", `{"media_type":"movie","tmdb_id":77,"title":"Film"}`); code != http.StatusCreated || len(f.creates) != 1 {
		t.Errorf("film: %d %v", code, f.creates)
	}
	// An old page that still sends a series to Silo must be reloaded.
	if code, out := call(t, s, "POST", "/api/request", meraBody); code != http.StatusConflict || len(f.creates) != 1 {
		t.Errorf("series: %d %v", code, out)
	}
	s, _ = requestServer(t, nil)
	if it, _ := nextItem(t, s); it.Direct {
		t.Error("direct without the setting")
	}
}

// Which season a sequel is: the episode airing on its start day, else a guess.
func TestSequelSeason(t *testing.T) {
	s, f := requestServer(t, addOn)
	f.episodes = `[{"seasonNumber":1,"airDate":"2025-01-05"},{"seasonNumber":3,"airDate":"2027-01-05"}]`
	it := &Item{Format: "TV", Start: "2027-01-05", sequel: true, tvdbID: 4, tvdbSeason: 2, tvdbGuess: true}
	sr := sonarr.Series{ID: 9, TVDBID: 4, Title: "X", Seasons: []sonarr.SeasonStats{{Number: 1}, {Number: 2}, {Number: 3}}}
	_, sc := s.addSettings()
	if n, guessed := s.seasonOf(context.Background(), sc, it, sr); n != 3 || guessed {
		t.Errorf("in Sonarr: %d %v", n, guessed)
	}
	sr.ID = 0
	if n, guessed := s.seasonOf(context.Background(), sc, it, sr); n != 2 || !guessed {
		t.Errorf("not in Sonarr: %d %v", n, guessed)
	}
	sr.Seasons = sr.Seasons[:1]
	if n, _ := s.seasonOf(context.Background(), sc, it, sr); n != 0 {
		t.Errorf("season TheTVDB does not list: %d", n)
	}
	it = &Item{Format: "TV", tvdbID: 4, tvdbSeason: 1}
	if n, guessed := s.seasonOf(context.Background(), sc, it, sr); n != 1 || guessed {
		t.Errorf("mapped: %d %v", n, guessed)
	}
}

func pickOf(s *server) (int, int) {
	s.res.mu.Lock()
	defer s.res.mu.Unlock()
	m := s.res.matches[5]
	return m.PickedTVDB, m.PickedSeason
}

// Requesting another season, or several, does not change which one the title is.
func TestRequestKeepsTheTitlesOwnSeason(t *testing.T) {
	for _, seasons := range []string{`[2]`, `[1,2]`} {
		s, f := requestServer(t, addOn)
		f.library = strings.Replace(meraLibrary, `2,"monitored":true`, `2,"monitored":false`, 1)
		if code, out := call(t, s, "POST", "/api/series", `{"anilist_id":5,"tvdb_id":486194,"seasons":`+seasons+`}`); code != http.StatusCreated {
			t.Fatalf("%d %v", code, out)
		}
		if id, n := pickOf(s); id != 0 && n != 1 {
			t.Errorf("%s: picked %d S%d", seasons, id, n)
		}
		if it, _ := nextItem(t, s); it.Total != 12 || it.Files != 0 {
			t.Errorf("%s: card shows another season: %+v", seasons, it)
		}
	}
}

// The link between a title and a season can be set without touching Sonarr.
func TestLinkOnly(t *testing.T) {
	s, f := requestServer(t, addOn)
	f.lookup = `[]`
	f.library = strings.Replace(strings.Replace(meraLibrary, "Mera × Death: The Strange Love Between Me and the Reaper", "Something Else", 1), "2027-01-05", "2020-01-05", 1)
	if it, _ := nextItem(t, s); it.Requested != "" {
		t.Fatalf("%+v", it)
	}
	code, out := call(t, s, "POST", "/api/series", `{"anilist_id":5,"tvdb_id":486194,"seasons":[2],"link":true}`)
	if code != http.StatusOK || len(f.updates)+len(f.adds)+len(f.commands) != 0 {
		t.Fatalf("%d %v", code, out)
	}
	if it, _ := nextItem(t, s); it.Requested != "in_sonarr" || it.Files != 3 {
		t.Errorf("%+v", it)
	}
	for _, body := range []string{`{"anilist_id":5,"tvdb_id":486194,"seasons":[1,2],"link":true}`, `{"anilist_id":5,"tvdb_id":486194,"seasons":[9],"link":true}`} {
		if code, _ := call(t, s, "POST", "/api/series", body); code < 400 {
			t.Errorf("%s: %d", body, code)
		}
	}
}

func TestDirectAvailableOnlyWhenOver(t *testing.T) {
	series := map[int]sonarr.Series{4: {ID: 1, TVDBID: 4, Monitored: true, Seasons: []sonarr.SeasonStats{{Number: 1, FileCount: 12, TotalCount: 12, Monitored: true}}}}
	for _, tc := range []struct {
		it   Item
		want string
	}{
		{Item{Status: "FINISHED"}, "available"},
		{Item{Status: "RELEASING", Episodes: 12}, "available"},
		{Item{Status: "RELEASING", Episodes: 24}, "in_sonarr"},
		{Item{Status: "NOT_YET_RELEASED", Episodes: 12}, "in_sonarr"},
		{Item{Status: "RELEASING", Episodes: 12, sequel: true}, "in_sonarr"}, // the 12 are the first cour's
	} {
		it := tc.it
		it.Format, it.tvdbID, it.tvdbSeason = "TV", 4, 1
		if applyDirect([]*Item{&it}, series, nil); it.Requested != tc.want {
			t.Errorf("%+v: %q", tc.it, it.Requested)
		}
	}
	// A certain season TheTVDB does not list yet.
	it := Item{Format: "TV", tvdbID: 4, tvdbSeason: 2}
	if applyDirect([]*Item{&it}, series, nil); it.Lookup != "unlisted" || it.Requested != "" {
		t.Errorf("%+v", it)
	}
}

// If only the automatic match fails, the user can still search.
func TestFailedMatchLeavesTheSearch(t *testing.T) {
	s, f := requestServer(t, addOn)
	f.lookup = ""
	if code, out := call(t, s, "GET", "/api/series?anilist_id=5", ""); code != http.StatusOK || out["series"] != nil {
		t.Errorf("%d %v", code, out)
	}
}

func TestSeasonNotListedYet(t *testing.T) {
	s, f := requestServer(t, addOn)
	f.library = meraLibrary
	s.res.matches = map[int]savedMatch{5: {MediaType: "series", PickedTVDB: 486194, PickedSeason: 3}}
	if _, out := call(t, s, "GET", "/api/series?anilist_id=5", ""); out["season"] != float64(0) || out["missing"] != true {
		t.Errorf("%v", out)
	}
}

// A spin-off TheTVDB lists by itself is not the prequel's next season.
func TestOwnSeriesBeatsGuess(t *testing.T) {
	s, _ := requestServer(t, addOn)
	s.res.matches = map[int]savedMatch{1: {MediaType: "series", TVDBID: 7}}
	it := &Item{AniListID: 1, Format: "TV", sequel: true, tvdbID: 4, tvdbSeason: 2, tvdbGuess: true}
	if s.applyMatches([]*Item{it}, arrLists{}); it.tvdbID != 7 || it.tvdbSeason != 1 || it.tvdbGuess {
		t.Errorf("%+v", it)
	}
}

// Single episodes monitored in other seasons of a sleeping series stay asleep.
func TestWakingLeavesSingleEpisodesOff(t *testing.T) {
	s, f := requestServer(t, addOn)
	f.library = strings.Replace(meraLibrary, `"monitored":true,"qualityProfileId"`, `"monitored":false,"qualityProfileId"`, 1)
	f.episodes = `[{"id":31,"seasonNumber":1,"monitored":true},{"id":32,"seasonNumber":2,"monitored":true},{"id":33,"seasonNumber":2,"monitored":false}]`
	call(t, s, "POST", "/api/series", meraDirect)
	if len(f.episodeOff) != 1 || !strings.Contains(f.episodeOff[0], `[32]`) || !strings.Contains(f.episodeOff[0], `"monitored":false`) || len(f.updates) != 1 {
		t.Errorf("%v %v", f.episodeOff, f.updates)
	}
}

// Requests of different profiles change one series one after the other.
func TestSonarrChangesAreSerial(t *testing.T) {
	s, _ := requestServer(t, addOn)
	s.requestWait = 50 * time.Millisecond
	s.arrWrite.Lock()
	code, _ := call(t, s, "POST", "/api/series", meraDirect)
	s.arrWrite.Unlock()
	if code != http.StatusAccepted {
		t.Errorf("did not wait: %d", code)
	}
	for range 100 {
		if code, _ = call(t, s, "GET", "/api/request-result?media_type=tvdb&tmdb_id=486194", ""); code != http.StatusAccepted {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if code != http.StatusCreated {
		t.Errorf("%d", code)
	}
}

// Until Sonarr's episodes tell which season a sequel is, the card must not
// offer a request: the season may be monitored already.
func TestSequelIsCheckedFirst(t *testing.T) {
	series := map[int]sonarr.Series{4: {ID: 1, TVDBID: 4, Title: "X", Monitored: true, Seasons: []sonarr.SeasonStats{{Number: 1}, {Number: 2, FileCount: 2, TotalCount: 8, Monitored: true}}}}
	sequel := func() *Item {
		return &Item{AniListID: 1, Format: "TV", Title: "Y", sequel: true, tvdbID: 4, tvdbSeason: 2, tvdbGuess: true, sonarrID: 1}
	}
	it := sequel()
	if applyDirect([]*Item{it}, series, nil); it.Requested != "" || it.Lookup != "searching" {
		t.Errorf("before: %+v", it)
	}
	it = sequel()
	if applyDirect([]*Item{it}, series, map[int]sonarrProof{1: {season: 2}}); it.Requested != "in_sonarr" || it.Files != 2 || it.Lookup != "" {
		t.Errorf("after: %+v", it)
	}
	// The mapping list may name the series but no season.
	open := sequel()
	open.tvdbGuess, open.tvdbSeason = false, 0
	if applyDirect([]*Item{open}, series, map[int]sonarrProof{1: {season: 2}}); open.Requested != "in_sonarr" {
		t.Errorf("without a season: %+v", open)
	}
	// The check is also due without a TMDB title, even if that was not found.
	r := &resolver{misses: map[string]miss{missKey("p1", 1): {retry: time.Now().Add(time.Hour)}}}
	if jobs := r.pendingJobs(time.Now(), "p1", []*Item{sequel()}); len(jobs) != 1 {
		t.Errorf("not checked: %v", jobs)
	}
}

// Card and dialog agree on the season of a title that matches by itself.
func TestCardUsesTheTitlesOwnSeason(t *testing.T) {
	series := map[int]sonarr.Series{4: {ID: 1, TVDBID: 4, Title: "Great Y", Year: 2027, FirstAired: "2027-01-05", Monitored: true, Seasons: []sonarr.SeasonStats{{Number: 1, TotalCount: 8, Monitored: true}}}}
	it := &Item{AniListID: 1, Format: "TV", Title: "Great Y", Start: "2027-01-05", Year: 2027, sequel: true, tvdbID: 4, tvdbGuess: true, sonarrID: 1}
	if applyDirect([]*Item{it}, series, nil); it.Requested != "in_sonarr" {
		t.Errorf("%+v", it)
	}
}
