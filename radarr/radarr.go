// Package radarr reads the movies of a Radarr instance from its v3 API. It
// only reads; it never changes anything in Radarr.
package radarr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const maxBody = 64 << 20

// Movie is one Radarr movie.
type Movie struct {
	TMDBID int
	Title  string
	// AltTitles are the original title and Radarr's other names.
	AltTitles []string
	Year      int
	InCinemas string // YYYY-MM-DD, empty when unknown
	Monitored bool
	Genres    []string
}

// Client talks to one Radarr instance.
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

// Movies returns all movies keyed by TMDB ID.
func (c *Client) Movies(ctx context.Context) (map[int]Movie, error) {
	list, err := c.get(ctx, "/api/v3/movie")
	if err != nil {
		return nil, err
	}
	out := make(map[int]Movie, len(list))
	for _, m := range list {
		out[m.TMDBID] = m
	}
	return out, nil
}

// Lookup searches TMDB through Radarr, also for films Radarr does not have.
// It adds nothing.
func (c *Client) Lookup(ctx context.Context, term string) ([]Movie, error) {
	return c.get(ctx, "/api/v3/movie/lookup?"+url.Values{"term": {term}}.Encode())
}

// PageURL is the address of the film's page in Radarr's own interface.
func (c *Client) PageURL(m Movie) string {
	return c.baseURL + "/movie/" + strconv.Itoa(m.TMDBID)
}

func (c *Client) get(ctx context.Context, path string) ([]Movie, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, fmt.Errorf("radarr: %w", err)
	}
	req.Header.Set("X-Api-Key", c.apiKey)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, errors.New("radarr: request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("radarr: http %d", resp.StatusCode)
	}
	var raw []struct {
		TMDBID          int    `json:"tmdbId"`
		Title           string `json:"title"`
		OriginalTitle   string `json:"originalTitle"`
		AlternateTitles []struct {
			Title string `json:"title"`
		} `json:"alternateTitles"`
		Year      int      `json:"year"`
		InCinemas string   `json:"inCinemas"`
		Monitored bool     `json:"monitored"`
		Genres    []string `json:"genres"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&raw); err != nil {
		return nil, fmt.Errorf("radarr: decode: %w", err)
	}
	out := make([]Movie, 0, len(raw))
	for _, r := range raw {
		if r.TMDBID <= 0 {
			continue
		}
		m := Movie{TMDBID: r.TMDBID, Title: r.Title, Year: r.Year, Monitored: r.Monitored, Genres: r.Genres}
		if r.OriginalTitle != "" {
			m.AltTitles = append(m.AltTitles, r.OriginalTitle)
		}
		for _, alt := range r.AlternateTitles {
			m.AltTitles = append(m.AltTitles, alt.Title)
		}
		if len(r.InCinemas) >= 10 {
			m.InCinemas = r.InCinemas[:10]
		}
		out = append(out, m)
	}
	return out, nil
}
