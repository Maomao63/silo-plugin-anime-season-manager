package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

func adminCall(t *testing.T, s *server, method, contentType, body string) (int, map[string]any) {
	t.Helper()
	h := viewerHeaders("p1")
	h["X-Silo-User-Role"] = "admin"
	h["Content-Type"] = contentType
	r, err := s.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: method, Path: "/api/sonarr-options", Headers: h, Body: []byte(body)})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	_ = json.Unmarshal(r.GetBody(), &out)
	return int(r.GetStatusCode()), out
}

const jsonType = "application/json"

// The lists come from Sonarr, and what is chosen is used for the next series.
func TestChooseProfileAndFolder(t *testing.T) {
	s, f := requestServer(t, map[string]any{"enabled": true})
	code, out := adminCall(t, s, "GET", "", "")
	if code != http.StatusOK || out["profile"] != "" || out["folder"] != "/media/anime" {
		t.Fatalf("%d %v", code, out) // two profiles: none chosen; one folder: that one
	}
	if got := out["profiles"].([]any); !slices.Equal(got, []any{"Anime HD", "Anime Japanese"}) {
		t.Fatalf("%v", got)
	}
	if code, out = adminCall(t, s, "POST", jsonType, `{"profile":"Anime Japanese","folder":"/media/anime"}`); code != http.StatusOK {
		t.Fatalf("%d %v", code, out)
	}
	if _, out = adminCall(t, s, "GET", "", ""); out["profile"] != "Anime Japanese" {
		t.Fatalf("not kept: %v", out)
	}
	call(t, s, "POST", "/api/series", meraDirect)
	var got struct {
		QualityProfileID int `json:"qualityProfileId"`
	}
	if len(f.adds) != 1 || json.Unmarshal([]byte(f.adds[0]), &got) != nil || got.QualityProfileID != 22 {
		t.Fatalf("%v", f.adds)
	}
}

// What was typed into the settings of 0.9.0 still counts until a choice is made.
func TestTypedSettingsStillCount(t *testing.T) {
	s, _ := requestServer(t, addOn)
	if _, out := adminCall(t, s, "GET", "", ""); out["profile"] != "Anime HD" {
		t.Fatalf("%v", out)
	}
}

func TestOptionsAreForAdmins(t *testing.T) {
	s, _ := requestServer(t, map[string]any{"enabled": true})
	if code, _ := call(t, s, "GET", "/api/sonarr-options", ""); code != http.StatusForbidden {
		t.Errorf("read: %d", code)
	}
	if code, _ := call(t, s, "POST", "/api/sonarr-options", `{"profile":"Anime HD","folder":"/media/anime"}`); code != http.StatusForbidden {
		t.Errorf("write: %d", code)
	}
	if code, _ := adminCall(t, s, "POST", "text/plain", `{"profile":"Anime HD","folder":"/media/anime"}`); code != http.StatusUnsupportedMediaType {
		t.Errorf("form post: %d", code)
	}
	for _, body := range []string{`{"profile":"Nope","folder":"/media/anime"}`, `{"profile":"Anime HD","folder":"/else"}`, `{}`} {
		if code, _ := adminCall(t, s, "POST", jsonType, body); code != http.StatusBadRequest {
			t.Errorf("%s: %d", body, code)
		}
	}
	off, _ := requestServer(t, nil)
	if code, _ := adminCall(t, off, "GET", "", ""); code != http.StatusConflict {
		t.Errorf("switched off: %d", code)
	}
}

// The page offers the choice to administrators only, and only when it matters.
func TestPageOffersChoice(t *testing.T) {
	for _, tc := range []struct {
		add   map[string]any
		admin bool
		want  bool
	}{{map[string]any{"enabled": true}, true, true}, {map[string]any{"enabled": true}, false, false}, {nil, true, false}} {
		s, _ := requestServer(t, tc.add)
		h := viewerHeaders("p1")
		if tc.admin {
			h["X-Silo-User-Role"] = "admin"
		}
		r, _ := s.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "GET", Path: "/api/seasons", Headers: h})
		var out seasonsResponse
		if err := json.Unmarshal(r.GetBody(), &out); err != nil || out.SonarrOptions != tc.want {
			t.Errorf("%+v: %v %v", tc, out.SonarrOptions, err)
		}
	}
}
