package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"time"

	"github.com/Maomao63/silo-plugin-anime-season-manager/anilist"
)

// Silo stops a plugin that nobody has used for 30 minutes, and everything in
// memory is gone. What is slow to get again is therefore kept in the host's
// instance state: AniList's seasons, and which titles were searched in vain.

const (
	missStateKey = "misses"
	// maxState is the host's limit for one value.
	maxState = 256 << 10
	// stateWait bounds a read or write on the way to an answer.
	stateWait = 3 * time.Second
)

// seasonKey is one of four keys: next year's season replaces this year's.
func seasonKey(season anilist.Season) string { return "season-" + season.Name }

type savedSeason struct {
	Season  anilist.Season  `json:"season"`
	Fetched time.Time       `json:"fetched"`
	Media   []anilist.Media `json:"media"`
}

func (s *server) restoreSeason(season anilist.Season) ([]anilist.Media, time.Time, bool) {
	st := s.state()
	if st == nil {
		return nil, time.Time{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), stateWait)
	defer cancel()
	raw, found, err := st.ReadInstanceState(ctx, seasonKey(season))
	if err != nil || !found {
		return nil, time.Time{}, false
	}
	var saved savedSeason
	if err := unpack(raw, &saved); err != nil || saved.Season != season {
		return nil, time.Time{}, false
	}
	return saved.Media, saved.Fetched, true
}

func (s *server) keepSeason(season anilist.Season, media []anilist.Media, fetched time.Time) {
	st := s.state()
	if st == nil {
		return
	}
	raw, err := pack(savedSeason{Season: season, Fetched: fetched, Media: media})
	if err != nil || len(raw) > maxState {
		return // only a slower start
	}
	ctx, cancel := context.WithTimeout(context.Background(), stateWait)
	defer cancel()
	if err := st.WriteInstanceState(ctx, seasonKey(season), raw); err != nil {
		slog.Warn("anime-season: save season", "season", season, "error", err)
	}
}

func pack(v any) ([]byte, error) {
	var buf bytes.Buffer
	zip := gzip.NewWriter(&buf)
	if err := json.NewEncoder(zip).Encode(v); err != nil {
		return nil, err
	}
	err := zip.Close()
	return buf.Bytes(), err
}

func unpack(raw []byte, v any) error {
	zip, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	return json.NewDecoder(io.LimitReader(zip, 32<<20)).Decode(v)
}

type savedMiss struct {
	Retry  time.Time `json:"retry"`
	Lookup string    `json:"lookup"`
}

// savedMisses packs the searches that found nothing and need no retry yet; a
// failed search is tried again anyway.
func savedMisses(misses map[string]miss, now time.Time) []byte {
	out := map[string]savedMiss{}
	for key, m := range misses {
		if m.lookup != "" && now.Before(m.retry) {
			out[key] = savedMiss{Retry: m.retry, Lookup: m.lookup}
		}
	}
	raw, err := json.Marshal(out)
	if err != nil || len(raw) > maxState {
		return nil
	}
	return raw
}

// readMisses adds the saved ones to those of this process.
func (s *server) readMisses(ctx context.Context, st stateStore, misses map[string]miss) map[string]miss {
	out := map[string]miss{}
	raw, found, err := st.ReadInstanceState(ctx, missStateKey)
	saved := map[string]savedMiss{}
	if err == nil && found && json.Unmarshal(raw, &saved) == nil {
		for key, m := range saved {
			out[key] = miss{retry: m.Retry, lookup: m.Lookup}
		}
	}
	for key, m := range misses {
		out[key] = m
	}
	return out
}
