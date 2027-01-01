// Package sonarr reads series and their season statistics from Sonarr's v3
// API. It only reads, except for the calls in
// add.go and monitor.go.
package sonarr

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const maxBody = 64 << 20

// SeasonStats is one regular season (specials, season 0, are left out).
type SeasonStats struct {
	Number     int
	FileCount  int // episodes with a file
	TotalCount int // all episodes Sonarr knows, aired or not
	Monitored  bool
}

// Series is one Sonarr series.
type Series struct {
	ID     int
	TVDBID int
	TMDBID int // 0 when Sonarr does not know it
	Title  string
	Slug   string // names the series in the address of its page
	// AltTitles are Sonarr's other names for the series (e.g. romaji).
	AltTitles  []string
	Year       int
	FirstAired string // YYYY-MM-DD, empty when unknown
	Monitored  bool
	NewSeasons bool // Sonarr will monitor seasons that are listed later by itself
	Genres     []string
	Overview   string
	Seasons    []SeasonStats
	// Mark changes when files or switches of the series change in Sonarr, its
	// specials included.
	Mark string
}

// Season returns the statistics of season n.
func (s Series) Season(n int) (SeasonStats, bool) {
	for _, st := range s.Seasons {
		if st.Number == n {
			return st, true
		}
	}
	return SeasonStats{}, false
}

// Client talks to one Sonarr instance.
type Client struct {
	baseURL string
	apiKey  string
	http    *http.Client
}

// NewClient returns a client; one without an address or key is not configured.
func NewClient(baseURL, apiKey string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  apiKey,
		http:    &http.Client{Timeout: 30 * time.Second},
	}
}

// Configured reports whether an API key is set.
func (c *Client) Configured() bool { return c != nil && c.apiKey != "" && c.baseURL != "" }

// KeyWithoutAddress reports settings that were only half filled in.
func (c *Client) KeyWithoutAddress() bool { return c != nil && c.apiKey != "" && c.baseURL == "" }

// PageURL is the address of the series' page in Sonarr's own interface.
func (c *Client) PageURL(s Series) string {
	if s.Slug == "" {
		return ""
	}
	return c.baseURL + "/series/" + url.PathEscape(s.Slug)
}

// Series returns all series keyed by TVDB ID.
func (c *Client) Series(ctx context.Context) (map[int]Series, error) {
	list, err := c.get(ctx, "/api/v3/series")
	if err != nil {
		return nil, err
	}
	out := make(map[int]Series, len(list))
	for _, s := range list {
		out[s.TVDBID] = s
	}
	return out, nil
}

// Episode is one episode of a series.
type Episode struct {
	ID        int    `json:"id"`
	Season    int    `json:"seasonNumber"`
	Number    int    `json:"episodeNumber"`
	AirDate   string `json:"airDate"` // YYYY-MM-DD, empty when unknown
	Monitored bool   `json:"monitored"`
	HasFile   bool   `json:"hasFile"`
}

// Episodes returns the episodes of a series by its Sonarr ID.
func (c *Client) Episodes(ctx context.Context, seriesID int) ([]Episode, error) {
	var out []Episode
	err := c.fetch(ctx, "/api/v3/episode?seriesId="+strconv.Itoa(seriesID), &out)
	return out, err
}

// Lookup searches TheTVDB through Sonarr, also for series Sonarr does not
// have. It adds nothing.
func (c *Client) Lookup(ctx context.Context, term string) ([]Series, error) {
	return c.get(ctx, "/api/v3/series/lookup?"+url.Values{"term": {term}}.Encode())
}

func (c *Client) fetch(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return fmt.Errorf("sonarr: %w", err)
	}
	req.Header.Set("X-Api-Key", c.apiKey)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("sonarr: request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("sonarr: http %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(out); err != nil {
		return fmt.Errorf("sonarr: decode: %w", err)
	}
	return nil
}

func (c *Client) get(ctx context.Context, path string) ([]Series, error) {
	var raw []struct {
		ID              int    `json:"id"`
		TVDBID          int    `json:"tvdbId"`
		TMDBID          int    `json:"tmdbId"`
		Title           string `json:"title"`
		TitleSlug       string `json:"titleSlug"`
		AlternateTitles []struct {
			Title string `json:"title"`
		} `json:"alternateTitles"`
		Year       int      `json:"year"`
		FirstAired string   `json:"firstAired"`
		Monitored  bool     `json:"monitored"`
		NewItems   string   `json:"monitorNewItems"`
		Genres     []string `json:"genres"`
		Overview   string   `json:"overview"`
		Seasons    []struct {
			SeasonNumber int  `json:"seasonNumber"`
			Monitored    bool `json:"monitored"`
			Statistics   struct {
				EpisodeCount      int `json:"episodeCount"` // aired and monitored, or there
				EpisodeFileCount  int `json:"episodeFileCount"`
				TotalEpisodeCount int `json:"totalEpisodeCount"`
			} `json:"statistics"`
		} `json:"seasons"`
	}
	if err := c.fetch(ctx, path, &raw); err != nil {
		return nil, err
	}
	out := make([]Series, 0, len(raw))
	for _, r := range raw {
		if r.TVDBID == 0 {
			continue
		}
		s := Series{ID: r.ID, TVDBID: r.TVDBID, TMDBID: r.TMDBID, Title: r.Title, Slug: r.TitleSlug, Year: r.Year, Monitored: r.Monitored, NewSeasons: r.Monitored && r.NewItems == "all", Genres: r.Genres, Overview: r.Overview}
		if len(r.FirstAired) >= 10 {
			s.FirstAired = r.FirstAired[:10]
		}
		for _, alt := range r.AlternateTitles {
			s.AltTitles = append(s.AltTitles, alt.Title)
		}
		s.Mark = fmt.Sprintf("%t%v", r.Monitored, r.Seasons)
		for _, sn := range r.Seasons {
			if sn.SeasonNumber <= 0 {
				continue
			}
			s.Seasons = append(s.Seasons, SeasonStats{
				Number:     sn.SeasonNumber,
				FileCount:  sn.Statistics.EpisodeFileCount,
				TotalCount: sn.Statistics.TotalEpisodeCount,
				Monitored:  sn.Monitored,
			})
		}
		out = append(out, s)
	}
	return out, nil
}
