package anilist

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestEndSeason(t *testing.T) {
	var m Media
	m.EndDate.Year, m.EndDate.Month, m.EndDate.Day = 2027, 2, 10
	s, ok := m.EndSeason()
	if !ok || s != (Season{Name: "WINTER", Year: 2027}) {
		t.Fatalf("EndSeason = %v %v", s, ok)
	}
	// Started and ended in the first weeks of fall (all episodes at once):
	// a fall title.
	m.StartDate.Year, m.StartDate.Month, m.StartDate.Day = 2026, 10, 20
	m.EndDate.Year, m.EndDate.Month, m.EndDate.Day = 2026, 10, 20
	if s, _ := m.EndSeason(); s != (Season{Name: "FALL", Year: 2026}) {
		t.Fatalf("Oct 20 drop = %v, want FALL 2026", s)
	}
	// A finale in the first three weeks of a season belongs to the one
	// before, when the anime started before it.
	m.StartDate.Year, m.StartDate.Month, m.StartDate.Day = 2026, 7, 9
	m.EndDate.Year, m.EndDate.Month, m.EndDate.Day = 2026, 10, 1
	if s, _ := m.EndSeason(); s != (Season{Name: "SUMMER", Year: 2026}) {
		t.Fatalf("Oct 1 = %v, want SUMMER 2026", s)
	}
	m.EndDate.Month, m.EndDate.Day = 10, 25
	if s, _ := m.EndSeason(); s != (Season{Name: "FALL", Year: 2026}) {
		t.Fatalf("Oct 25 = %v, want FALL 2026", s)
	}
	m.StartDate.Year, m.StartDate.Month = 2025, 10
	m.EndDate.Month, m.EndDate.Day = 1, 3
	if s, _ := m.EndSeason(); s != (Season{Name: "FALL", Year: 2025}) {
		t.Fatalf("Jan 3 2026 = %v, want FALL 2025", s)
	}
	m.EndDate.Month, m.EndDate.Day = 0, 0
	if _, ok := m.EndSeason(); ok {
		t.Fatal("EndSeason without month must be false")
	}
}

func TestMediaByIDs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Variables struct {
				IDs []int `json:"ids"`
			} `json:"variables"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Variables.IDs) != 2 || body.Variables.IDs[0] != 1 || body.Variables.IDs[1] != 2 {
			t.Errorf("ids = %v", body.Variables.IDs)
		}
		_, _ = w.Write([]byte(`{"data":{"Page":{"pageInfo":{"hasNextPage":false},"media":[
			{"id":1,"format":"TV","status":"FINISHED","episodes":12,"endDate":{"year":2026,"month":12,"day":21}},
			{"id":2,"format":"TV","status":"FINISHED","episodes":12,"endDate":{"year":2025,"month":3,"day":1}}]}}}`))
	}))
	defer srv.Close()
	c := NewClient("test")
	c.SetEndpoint(srv.URL)
	media, err := c.Media(context.Background(), []int{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(media) != 2 || media[0].EndDate.Month != 12 {
		t.Fatalf("media = %+v", media)
	}
}
