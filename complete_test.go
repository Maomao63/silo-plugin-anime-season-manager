package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const (
	partLibrary = `[{"id":9,"tvdbId":486194,"tmdbId":77,"title":"Mera × Death: The Strange Love Between Me and the Reaper","titleSlug":"486194","monitored":true,"qualityProfileId":20,"firstAired":"2027-01-05T00:00:00Z","genres":["Animation"],"seasons":[{"seasonNumber":0,"monitored":false},{"seasonNumber":1,"monitored":false},{"seasonNumber":2,"monitored":false}]}]`
	// TMDB knew one episode, so Silo monitors only that one.
	partEpisodes = `[{"seasonNumber":1,"airDate":"2027-01-05","monitored":true},{"seasonNumber":1,"monitored":false},{"seasonNumber":2,"monitored":false}]`
)

func partServer(t *testing.T, add map[string]any) (*server, *requestFixture) {
	t.Helper()
	s, f := requestServer(t, add)
	f.detail = detailDoc(`["Animation"]`, `486194`)
	f.library, f.episodes = partLibrary, partEpisodes
	return s, f
}

// Silo monitors only the episodes TMDB lists: the rest of the requested season
// is switched on, and nothing else in the series changes.
func TestPartlyMonitoredSeasonIsCompleted(t *testing.T) {
	s, f := partServer(t, addOn)
	code, out := call(t, s, "POST", "/api/request", meraBody)
	if code != http.StatusCreated || out["warning"] != nil || out["message"] == nil || len(f.updates) != 1 {
		t.Fatalf("%d %v, updates %v", code, out, f.updates)
	}
	var got struct {
		ID               int  `json:"id"`
		QualityProfileID int  `json:"qualityProfileId"`
		Monitored        bool `json:"monitored"`
		Seasons          []struct {
			N int  `json:"seasonNumber"`
			M bool `json:"monitored"`
		} `json:"seasons"`
	}
	if err := json.Unmarshal([]byte(f.updates[0]), &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != 9 || got.QualityProfileID != 20 || !got.Monitored || len(got.Seasons) != 3 ||
		got.Seasons[0].M || !got.Seasons[1].M || got.Seasons[2].M {
		t.Errorf("%+v", got)
	}
}

func TestSeasonIsLeftAlone(t *testing.T) {
	for name, tc := range map[string]struct {
		add  map[string]any
		body string
		set  func(*requestFixture)
	}{
		"switched off": {add: nil},
		"already on": {add: addOn, set: func(f *requestFixture) {
			f.library = strings.Replace(partLibrary, `1,"monitored":false`, `1,"monitored":true`, 1)
		}},
		"none monitored":   {add: addOn, set: func(f *requestFixture) { f.episodes = strings.Replace(partEpisodes, "true", "false", 1) }},
		"other Sonarr":     {add: addOn, set: func(f *requestFixture) { f.library = `[]` }},
		"season uncertain": {add: addOn, body: strings.Replace(meraBody, `[1]`, `[1,2]`, 1)},
		"request failed":   {add: addOn, set: func(f *requestFixture) { f.answer = `{"state":"failed","outcome":"failed"}` }},
		"not yet approved": {add: addOn, set: func(f *requestFixture) { f.answer = `{"state":"pending","outcome":"active","is_anime":true}` }},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := partServer(t, tc.add)
			if tc.set != nil {
				tc.set(f)
			}
			body := tc.body
			if body == "" {
				body = meraBody
			}
			_, out := call(t, s, "POST", "/api/request", body)
			if len(f.updates) != 0 || out["warning"] != nil {
				t.Errorf("%v, updates %v", out, f.updates)
			}
		})
	}
}

// The request itself went through, so a failed change is only a warning.
func TestCompletingFails(t *testing.T) {
	s, f := partServer(t, addOn)
	f.putCode = http.StatusInternalServerError
	code, out := call(t, s, "POST", "/api/request", meraBody)
	if warning, _ := out["warning"].(string); code != http.StatusCreated || !strings.Contains(warning, "part of the season") {
		t.Fatalf("%d %v", code, out)
	}
}
