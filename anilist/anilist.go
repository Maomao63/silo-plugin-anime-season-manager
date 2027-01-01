// Package anilist reads seasonal anime from the public AniList GraphQL API.
//
// AniList needs no account or key. Answers are cached per season, so a page
// view costs at most a few requests every few hours.
package anilist

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

// DefaultEndpoint is the public AniList GraphQL API.
const DefaultEndpoint = "https://graphql.anilist.co"

const (
	perPage  = 50
	maxPages = 4 // the 200 most popular titles of a season are plenty
	maxBody  = 4 << 20
)

// Season is one AniList season: WINTER (Jan-Mar), SPRING (Apr-Jun),
// SUMMER (Jul-Sep) or FALL (Oct-Dec).
type Season struct {
	Name string // WINTER, SPRING, SUMMER, FALL
	Year int
}

var seasonOrder = []string{"WINTER", "SPRING", "SUMMER", "FALL"}

// SeasonOf returns the AniList season a date falls in.
func SeasonOf(t time.Time) Season {
	return Season{Name: seasonOrder[(int(t.Month())-1)/3], Year: t.Year()}
}

// Next returns the season after s.
func (s Season) Next() Season {
	for i, name := range seasonOrder {
		if name == s.Name {
			if i == len(seasonOrder)-1 {
				return Season{Name: seasonOrder[0], Year: s.Year + 1}
			}
			return Season{Name: seasonOrder[i+1], Year: s.Year}
		}
	}
	return s
}

// Label is the season's name for the page, e.g. "Fall 2026".
func (s Season) Label() string {
	names := map[string]string{"WINTER": "Winter", "SPRING": "Spring", "SUMMER": "Summer", "FALL": "Fall"}
	return fmt.Sprintf("%s %d", names[s.Name], s.Year)
}

// GermanLabel is the German name, e.g. "Herbst 2026".
func (s Season) GermanLabel() string {
	names := map[string]string{"WINTER": "Winter", "SPRING": "Frühling", "SUMMER": "Sommer", "FALL": "Herbst"}
	return fmt.Sprintf("%s %d", names[s.Name], s.Year)
}

// Media is one anime of a season.
type Media struct {
	ID          int      `json:"id"`
	IDMal       int      `json:"idMal"`
	Format      string   `json:"format"`
	Status      string   `json:"status"`
	Episodes    int      `json:"episodes"`
	Genres      []string `json:"genres"`
	Score       int      `json:"averageScore"`
	Popularity  int      `json:"popularity"`
	SiteURL     string   `json:"siteUrl"`
	Description string   `json:"description"`
	Title       struct {
		Romaji  string `json:"romaji"`
		English string `json:"english"`
		Native  string `json:"native"`
	} `json:"title"`
	Synonyms []string `json:"synonyms"`
	Cover    struct {
		ExtraLarge string `json:"extraLarge"`
		Large      string `json:"large"`
		Color      string `json:"color"`
	} `json:"coverImage"`
	StartDate struct {
		Year  int `json:"year"`
		Month int `json:"month"`
		Day   int `json:"day"`
	} `json:"startDate"`
	EndDate struct {
		Year  int `json:"year"`
		Month int `json:"month"`
		Day   int `json:"day"`
	} `json:"endDate"`
	Studios struct {
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"studios"`
	Relations struct {
		Edges []struct {
			RelationType string `json:"relationType"`
			Node         struct {
				ID     int    `json:"id"`
				Type   string `json:"type"`
				Format string `json:"format"`
			} `json:"node"`
		} `json:"edges"`
	} `json:"relations"`
}

// finaleGrace: a finale in the first three weeks of a season still belongs
// to the season before (e.g. a summer anime ending on October 1).
const finaleGrace = 21

// EndSeason is the season the anime ended (or is planned to end) in, with
// a finale in the first three weeks counted to the season before when the
// anime started earlier; false
// while AniList has no end year and month.
func (m Media) EndSeason() (Season, bool) {
	if m.EndDate.Year == 0 || m.EndDate.Month == 0 {
		return Season{}, false
	}
	if m.EndDate.Day == 0 {
		return SeasonOf(time.Date(m.EndDate.Year, time.Month(m.EndDate.Month), 1, 0, 0, 0, 0, time.UTC)), true
	}
	end := time.Date(m.EndDate.Year, time.Month(m.EndDate.Month), m.EndDate.Day, 0, 0, 0, 0, time.UTC)
	raw := SeasonOf(end)
	shifted := SeasonOf(end.AddDate(0, 0, -finaleGrace))
	// Only an anime that started before its end season ran over into it;
	// one that starts and ends in the same weeks (e.g. a full drop) stays.
	if shifted != raw && m.StartDate.Year > 0 && m.StartDate.Month > 0 {
		start := time.Date(m.StartDate.Year, time.Month(m.StartDate.Month), max(m.StartDate.Day, 1), 0, 0, 0, 0, time.UTC)
		if SeasonOf(start) == raw {
			return raw, true
		}
	}
	return shifted, true
}

// Prequels returns the AniList IDs of the anime's direct prequels.
func (m Media) Prequels() []int {
	var out []int
	for _, e := range m.Relations.Edges {
		if e.RelationType == "PREQUEL" && e.Node.Type == "ANIME" {
			out = append(out, e.Node.ID)
		}
	}
	return out
}

// DisplayTitle prefers the English title, then the romanised one.
func (m Media) DisplayTitle() string {
	if m.Title.English != "" {
		return m.Title.English
	}
	if m.Title.Romaji != "" {
		return m.Title.Romaji
	}
	return m.Title.Native
}

const seasonQuery = `query ($season: MediaSeason, $year: Int, $page: Int, $perPage: Int) {
  Page(page: $page, perPage: $perPage) {
    pageInfo { hasNextPage }
    media(season: $season, seasonYear: $year, type: ANIME, isAdult: false, sort: POPULARITY_DESC) {
      id idMal format status episodes genres averageScore popularity siteUrl
      description(asHtml: false)
      title { romaji english native } synonyms
      coverImage { extraLarge large color }
      startDate { year month day }
      endDate { year month day }
      studios(isMain: true) { nodes { name } }
      relations { edges { relationType node { id type format } } }
    }
  }
}`

const mediaQuery = `query ($ids: [Int], $page: Int, $perPage: Int) {
  Page(page: $page, perPage: $perPage) {
    pageInfo { hasNextPage }
    media(id_in: $ids, type: ANIME) {
      id idMal format status episodes siteUrl
      title { romaji english native } synonyms
      startDate { year month day }
      endDate { year month day }
      relations { edges { relationType node { id type format } } }
    }
  }
}`

// Client fetches seasons and caches them.
type Client struct {
	endpoint  string
	http      *http.Client
	userAgent string
	ttl       time.Duration
	now       func() time.Time

	mu     sync.Mutex
	cache  map[Season]cached
	failed map[Season]time.Time
	// fetching serialises refreshes so parallel cold page views fetch once.
	fetching sync.Mutex
	behind   map[Season]bool // refreshes running in the background

	// Restore and Keep, when set, carry the seasons over a restart.
	Restore func(s Season) (media []Media, fetched time.Time, ok bool)
	Keep    func(s Season, media []Media, fetched time.Time)
}

type cached struct {
	media   []Media
	fetched time.Time
}

// NewClient returns a client for the public AniList API.
func NewClient(userAgent string) *Client {
	return &Client{
		endpoint:  DefaultEndpoint,
		http:      &http.Client{Timeout: 20 * time.Second},
		userAgent: userAgent,
		ttl:       3 * time.Hour,
		now:       time.Now,
		cache:     map[Season]cached{},
		failed:    map[Season]time.Time{},
		behind:    map[Season]bool{},
	}
}

// SetEndpoint points the client somewhere else (tests).
func (c *Client) SetEndpoint(endpoint string) { c.endpoint = endpoint }

// staleFor is how long an old answer is still shown while a new one is fetched.
const staleFor = 7 * 24 * time.Hour

// Season returns the season's anime, most popular first. An answer that is out
// of date is returned at once and refreshed in the background. A failed refresh
// falls back to the last good answer when there is one.
func (c *Client) Season(ctx context.Context, s Season) ([]Media, error) {
	c.restore(s)
	if media, fresh, failedRecently := c.lookup(s); fresh {
		return media, nil
	} else if media != nil && c.usable(s) {
		if !failedRecently {
			c.refreshBehind(ctx, s)
		}
		return media, nil
	}
	return c.refresh(ctx, s)
}

func (c *Client) usable(s Season) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now().Sub(c.cache[s].fetched) < staleFor
}

func (c *Client) restore(s Season) {
	c.mu.Lock()
	_, known := c.cache[s]
	c.mu.Unlock()
	if known || c.Restore == nil {
		return
	}
	media, fetched, ok := c.Restore(s)
	if !ok || media == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, known := c.cache[s]; !known {
		c.cache[s] = cached{media: media, fetched: fetched}
	}
}

func (c *Client) refreshBehind(ctx context.Context, s Season) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.behind[s] {
		return
	}
	c.behind[s] = true
	go func() {
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		_, _ = c.refresh(bg, s)
		c.mu.Lock()
		delete(c.behind, s)
		c.mu.Unlock()
	}()
}

func (c *Client) refresh(ctx context.Context, s Season) ([]Media, error) {
	c.fetching.Lock()
	defer c.fetching.Unlock()
	media, fresh, failedRecently := c.lookup(s)
	if fresh {
		return media, nil
	}
	if failedRecently {
		// Last good answer, or nothing, until the back-off has passed.
		if media != nil {
			return media, nil
		}
		return nil, errors.New("anilist: unavailable, retrying later")
	}
	fetched, err := c.fetch(ctx, s)
	if err == nil && len(fetched) > 0 && c.Keep != nil {
		c.Keep(s, fetched, c.now())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.failed[s] = c.now()
		if media != nil {
			return media, nil
		}
		return nil, err
	}
	delete(c.failed, s)
	c.cache[s] = cached{media: fetched, fetched: c.now()}
	return fetched, nil
}

// lookup returns the cached media, whether it is fresh, and whether a fetch
// failed within the last two minutes.
func (c *Client) lookup(s Season) ([]Media, bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.cache[s]
	fresh := ok && c.now().Sub(entry.fetched) < c.ttl
	failedAt, failed := c.failed[s]
	return entry.media, fresh, failed && c.now().Sub(failedAt) < 2*time.Minute
}

func (c *Client) fetch(ctx context.Context, s Season) ([]Media, error) {
	var all []Media
	for page := 1; page <= maxPages; page++ {
		media, more, err := c.fetchPage(ctx, s, page)
		if err != nil {
			return nil, err
		}
		all = append(all, media...)
		if !more {
			break
		}
	}
	return all, nil
}

// Media returns the anime with the given AniList IDs (uncached), in blocks
// of 50 IDs.
func (c *Client) Media(ctx context.Context, ids []int) ([]Media, error) {
	var all []Media
	for start := 0; start < len(ids); start += perPage {
		end := min(start+perPage, len(ids))
		media, _, err := c.query(ctx, mediaQuery, map[string]any{"ids": ids[start:end], "page": 1, "perPage": perPage})
		if err != nil {
			return nil, err
		}
		all = append(all, media...)
	}
	return all, nil
}

func (c *Client) fetchPage(ctx context.Context, s Season, page int) ([]Media, bool, error) {
	return c.query(ctx, seasonQuery, map[string]any{"season": s.Name, "year": s.Year, "page": page, "perPage": perPage})
}

func (c *Client) query(ctx context.Context, query string, variables map[string]any) ([]Media, bool, error) {
	body, _ := json.Marshal(map[string]any{"query": query, "variables": variables})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, false, fmt.Errorf("anilist: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, false, fmt.Errorf("anilist: read: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("anilist: http %d", resp.StatusCode)
	}
	var out struct {
		Data struct {
			Page struct {
				PageInfo struct {
					HasNextPage bool `json:"hasNextPage"`
				} `json:"pageInfo"`
				Media []Media `json:"media"`
			} `json:"Page"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, false, fmt.Errorf("anilist: decode: %w", err)
	}
	if len(out.Errors) > 0 {
		return nil, false, errors.New("anilist: " + out.Errors[0].Message)
	}
	return out.Data.Page.Media, out.Data.Page.PageInfo.HasNextPage, nil
}
