package radarr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestMovies(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v3/movie" || r.Header.Get("X-Api-Key") != "k" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`[{"tmdbId":5,"title":"Film","originalTitle":"映画","alternateTitles":[{"title":"Eiga"}],"year":2026,"inCinemas":"2026-10-03T00:00:00Z","monitored":true},{"title":"ohne Nummer"}]`))
	}))
	defer srv.Close()
	got, err := NewClient(srv.URL+"/", "k").Movies(context.Background())
	want := map[int]Movie{5: {TMDBID: 5, Title: "Film", AltTitles: []string{"映画", "Eiga"}, Year: 2026, InCinemas: "2026-10-03", Monitored: true}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v %v", got, err)
	}
	_, err = NewClient(srv.URL, "geheim").Movies(context.Background())
	if err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "geheim") {
		t.Fatalf("err = %v", err)
	}
}
