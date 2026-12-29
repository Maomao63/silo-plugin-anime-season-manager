package sonarr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestSeriesParses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v3/series" || r.Header.Get("X-Api-Key") != "k" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`[{"id":7,"tvdbId":400,"tmdbId":9,"title":"Serie A","alternateTitles":[{"title":"A Romaji"}],"year":2027,"firstAired":"2027-01-10T00:00:00Z","monitored":true,"seasons":[
			{"seasonNumber":0,"statistics":{"episodeFileCount":2,"totalEpisodeCount":2}},
			{"seasonNumber":1,"monitored":true,"statistics":{"episodeFileCount":24,"totalEpisodeCount":24}}]}]`))
	}))
	defer srv.Close()
	m, err := NewClient(srv.URL, "k").Series(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []SeasonStats{{Number: 1, FileCount: 24, TotalCount: 24, Monitored: true}}
	if got := m[400]; got.ID != 7 || !reflect.DeepEqual(got.Seasons, want) {
		t.Fatalf("series = %+v", got)
	}
	if got := m[400]; got.TMDBID != 9 || got.Year != 2027 || got.FirstAired != "2027-01-10" || !got.Monitored || !reflect.DeepEqual(got.AltTitles, []string{"A Romaji"}) {
		t.Fatalf("series = %+v", got)
	}
}

func TestSeriesBadKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	_, err := NewClient(srv.URL, "geheimerschluessel").Series(context.Background())
	if err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "geheimerschluessel") {
		t.Fatalf("err = %v", err)
	}
}
