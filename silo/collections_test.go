package silo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCollectionsOnlyOwn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/collections" || r.Header.Get("X-Profile-Id") != "p1" {
			t.Errorf("unexpected %s %s profile=%q", r.Method, r.URL.Path, r.Header.Get("X-Profile-Id"))
		}
		_, _ = w.Write([]byte(`{"groups":[],"items":[
			{"id":"c1","name":"Fall 2026-Finish","collection_type":"manual","profile_id":"p1","item_count":2},
			{"id":"c2","name":"Fall 2026-Finish","collection_type":"manual","profile_id":"p2","item_count":0}]}`))
	}))
	defer srv.Close()
	got, err := NewClient(srv.URL, "k").Collections(context.Background(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "c1" || got[0].ItemCount != 2 {
		t.Fatalf("collections = %+v", got)
	}
}

func TestCreateCollection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.Method != http.MethodPost || r.URL.Path != "/api/v2/collections" ||
			body["name"] != "Fall 2026-Finish" || body["collection_type"] != "manual" {
			t.Errorf("unexpected %s %s %v", r.Method, r.URL.Path, body)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"c9","name":"Fall 2026-Finish","collection_type":"manual","profile_id":"p1"}`))
	}))
	defer srv.Close()
	c, err := NewClient(srv.URL, "k").CreateCollection(context.Background(), "p1", "Fall 2026-Finish", "x")
	if err != nil || c.ID != "c9" {
		t.Fatalf("c = %+v err = %v", c, err)
	}
}

func TestCollectionItemIDsPages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/collections/c1/items" {
			t.Errorf("path %s", r.URL.Path)
		}
		if r.URL.Query().Get("cursor") == "" {
			_, _ = w.Write([]byte(`{"items":[{"media_item_id":"m1"}],"page":{"has_more":true,"next_cursor":"n2"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"media_item_id":"m2"}],"page":{"has_more":false}}`))
	}))
	defer srv.Close()
	ids, err := NewClient(srv.URL, "k").CollectionItemIDs(context.Background(), "p1", "c1")
	if err != nil || !ids["m1"] || !ids["m2"] || len(ids) != 2 {
		t.Fatalf("ids = %v err = %v", ids, err)
	}
}

func TestAddRemoveCollectionItem(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodPut {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if _, ok := body["position"]; !ok {
				t.Errorf("PUT without position")
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "k")
	if err := c.AddCollectionItem(context.Background(), "p1", "c1", "m1"); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveCollectionItem(context.Background(), "p1", "c1", "m1"); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0] != "PUT /api/v2/collections/c1/items/m1" || calls[1] != "DELETE /api/v2/collections/c1/items/m1" {
		t.Fatalf("calls = %v", calls)
	}
}

func TestCollectionGone(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "k")
	if _, err := c.CollectionItemIDs(context.Background(), "p1", "c1"); !errors.Is(err, ErrCollectionGone) {
		t.Fatalf("items err = %v", err)
	}
	if err := c.AddCollectionItem(context.Background(), "p1", "c1", "m1"); !errors.Is(err, ErrCollectionGone) {
		t.Fatalf("add err = %v", err)
	}
}

func TestRetriesAfterRateLimit(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits <= 2 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	if err := NewClient(srv.URL, "k").AddCollectionItem(context.Background(), "p1", "c1", "m1"); err != nil || hits != 3 {
		t.Fatalf("err = %v hits = %d", err, hits)
	}
}

func TestGivesUpAfterRepeatedRateLimit(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	err := NewClient(srv.URL, "k").AddCollectionItem(context.Background(), "p1", "c1", "m1")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests || hits != 4 {
		t.Fatalf("err = %v hits = %d", err, hits)
	}
}

func TestCreateIsNotRetried(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	if _, err := NewClient(srv.URL, "k").CreateCollection(context.Background(), "p1", "x", ""); err == nil || hits != 1 {
		t.Fatalf("err = %v hits = %d", err, hits)
	}
}
