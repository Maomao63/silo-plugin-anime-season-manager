// Package mapping turns AniList IDs into TMDB IDs (and the TMDB season) with
// the community list Fribb/anime-lists, which Silo's request flow needs.
package mapping

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

// DefaultURL is the full Fribb/anime-lists mapping (about 8 MB).
const DefaultURL = "https://raw.githubusercontent.com/Fribb/anime-lists/master/anime-list-full.json"

const maxBody = 64 << 20

// errRecentFailure is returned while a failed first download is recent, so
// page views do not queue behind repeated 60 s attempts.
var errRecentFailure = errors.New("mapping: list unavailable, retrying later")

// Entry is what the list knows about one AniList ID.
type Entry struct {
	AniListID  int
	TMDBTV     int   // TMDB series ID, 0 when none
	TMDBMovies []int // TMDB movie IDs, empty when none
	TMDBSeason int   // season of TMDBTV this entry is, 0 when unknown
	TVDBID     int
	TVDBSeason int
	// Special: TheTVDB files it under the specials (season 0) of the series.
	// TVDBSeason 0 alone also stands for an unknown season.
	Special    bool
	TVDBOffset int // episodes of the TVDB season before its first one
}

// HasTMDB reports whether the entry names any TMDB title.
func (e Entry) HasTMDB() bool { return e.TMDBTV > 0 || len(e.TMDBMovies) > 0 }

type rawEntry struct {
	AniListID int `json:"anilist_id"`
	TVDBID    int `json:"tvdb_id"`
	TMDB      *struct {
		TV    int   `json:"tv"`
		Movie []int `json:"movie"`
	} `json:"themoviedb_id"`
	Season *struct {
		TVDB *int `json:"tvdb"`
		TMDB int  `json:"tmdb"`
	} `json:"season"`
	Offset *struct {
		TVDB int `json:"tvdb"`
	} `json:"episode_offset"`
}

// Parse reads the list and indexes it by AniList ID.
func Parse(r io.Reader) (map[int]Entry, error) {
	var raw []json.RawMessage
	if err := json.NewDecoder(r).Decode(&raw); err != nil {
		return nil, fmt.Errorf("mapping: decode: %w", err)
	}
	out := make(map[int]Entry, len(raw)/2)
	for _, item := range raw {
		var e rawEntry
		// One odd entry must not sink the whole list.
		if err := json.Unmarshal(item, &e); err != nil || e.AniListID <= 0 {
			continue
		}
		entry := Entry{AniListID: e.AniListID, TVDBID: e.TVDBID}
		if e.TMDB != nil {
			entry.TMDBTV = e.TMDB.TV
			entry.TMDBMovies = e.TMDB.Movie
		}
		if e.Season != nil {
			entry.TMDBSeason = e.Season.TMDB
			if n := e.Season.TVDB; n != nil {
				entry.TVDBSeason = *n
				entry.Special = *n == 0 && e.TVDBID > 0
			}
		}
		if e.Offset != nil {
			entry.TVDBOffset = e.Offset.TVDB
		}
		out[e.AniListID] = entry
	}
	return out, nil
}

// Store downloads the list once a day and keeps it in memory.
type Store struct {
	url       string
	http      *http.Client
	userAgent string
	ttl       time.Duration
	now       func() time.Time

	mu       sync.Mutex
	entries  map[int]Entry
	fetched  time.Time
	failedAt time.Time // last failed download without any list in memory
	// loading serialises downloads so parallel page views fetch once.
	loading sync.Mutex
}

// NewStore returns a store for the public list.
func NewStore(userAgent string) *Store {
	return &Store{
		url:       DefaultURL,
		http:      &http.Client{Timeout: 60 * time.Second},
		userAgent: userAgent,
		ttl:       24 * time.Hour,
		now:       time.Now,
	}
}

// SetURL points the store somewhere else (tests).
func (s *Store) SetURL(url string) { s.url = url }

// Entries returns the current index. A failed refresh keeps the old one.
func (s *Store) Entries(ctx context.Context) (map[int]Entry, error) {
	if entries, fresh := s.current(); fresh {
		return entries, nil
	}
	s.loading.Lock()
	defer s.loading.Unlock()
	entries, fresh := s.current()
	if fresh {
		return entries, nil
	}
	if entries == nil {
		s.mu.Lock()
		failedAt := s.failedAt
		s.mu.Unlock()
		if !failedAt.IsZero() && s.now().Sub(failedAt) < 5*time.Minute {
			return nil, errRecentFailure
		}
	}
	loaded, err := s.download(ctx)
	if err != nil {
		if entries == nil {
			s.mu.Lock()
			s.failedAt = s.now()
			s.mu.Unlock()
		}
		if entries != nil {
			// Try again in an hour rather than on every page view.
			s.mu.Lock()
			s.fetched = s.now().Add(-s.ttl + time.Hour)
			s.mu.Unlock()
			return entries, nil
		}
		return nil, err
	}
	s.mu.Lock()
	s.entries, s.fetched = loaded, s.now()
	s.mu.Unlock()
	return loaded, nil
}

func (s *Store) current() (map[int]Entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entries, s.entries != nil && s.now().Sub(s.fetched) < s.ttl
}

func (s *Store) download(ctx context.Context) (map[int]Entry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if err != nil {
		return nil, err
	}
	if s.userAgent != "" {
		req.Header.Set("User-Agent", s.userAgent)
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("mapping: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mapping: http %d", resp.StatusCode)
	}
	return Parse(io.LimitReader(resp.Body, maxBody))
}
