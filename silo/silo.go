// Package silo calls the Silo API v2 request endpoints with an account API
// key, acting as one profile of that account.
package silo

import (
	"bytes"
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

// DefaultBaseURL is Silo's own listener as seen from a plugin process,
// which runs inside the Silo container.
const DefaultBaseURL = "http://127.0.0.1:8080"

const maxBody = 8 << 20

// ErrNotConfigured means no API key is set.
var ErrNotConfigured = errors.New("silo api key not configured")

// APIError is a non-2xx answer from Silo.
type APIError struct {
	Status int
	Title  string
	Detail string
}

func (e *APIError) Error() string {
	msg := e.Detail
	if msg == "" {
		msg = e.Title
	}
	return fmt.Sprintf("silo: http %d: %s", e.Status, msg)
}

// Client is a small Silo API client. It is safe for concurrent use once
// configured.
type Client struct {
	baseURL string
	apiKey  string
	http    *http.Client
}

// NewClient returns a client; an empty baseURL means DefaultBaseURL.
func NewClient(baseURL, apiKey string) *Client {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		apiKey:  apiKey,
		http:    &http.Client{Timeout: 20 * time.Second},
	}
}

// Configured reports whether a key is set.
func (c *Client) Configured() bool { return c != nil && c.apiKey != "" }

// maxRateLimitRetries is how often a rate-limited (429) read, add or remove
// is tried again. A create (POST) is never repeated: it is not idempotent.
const maxRateLimitRetries = 3

// do sends one request; on 429 it waits for Retry-After (2 s when missing,
// at most 60 s) and tries again, except for POST.
func (c *Client) do(ctx context.Context, method, path, profileID string, query url.Values, body any, out any) error {
	for attempt := 0; ; attempt++ {
		wait, err := c.doOnce(ctx, method, path, profileID, query, body, out)
		var apiErr *APIError
		if err == nil || method == http.MethodPost || attempt >= maxRateLimitRetries ||
			!errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
	}
}

func retryAfter(h string) time.Duration {
	secs, err := strconv.Atoi(strings.TrimSpace(h))
	if err != nil || secs < 0 {
		return 2 * time.Second
	}
	return min(time.Duration(secs)*time.Second, 60*time.Second)
}

func (c *Client) doOnce(ctx context.Context, method, path, profileID string, query url.Values, body any, out any) (time.Duration, error) {
	if !c.Configured() {
		return 0, ErrNotConfigured
	}
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if profileID != "" {
		req.Header.Set("X-Profile-Id", profileID)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("silo: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return 0, fmt.Errorf("silo: read: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		apiErr := &APIError{Status: resp.StatusCode}
		var problem struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}
		if json.Unmarshal(raw, &problem) == nil {
			apiErr.Title, apiErr.Detail = problem.Title, problem.Detail
		}
		return retryAfter(resp.Header.Get("Retry-After")), apiErr
	}
	if out == nil || len(raw) == 0 {
		return 0, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return 0, fmt.Errorf("silo: decode: %w", err)
	}
	return 0, nil
}

// Profile is a household profile of the key's account.
type Profile struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	RequestsAllowed *bool  `json:"requests_allowed"`
}

// Profiles lists the profiles of the key's account.
func (c *Client) Profiles(ctx context.Context) ([]Profile, error) {
	var out struct {
		Items []Profile `json:"items"`
	}
	err := c.do(ctx, http.MethodGet, "/api/v2/profiles", "", nil, nil, &out)
	return out.Items, err
}

// KeyOwner tells which account the configured key belongs to. Profile IDs
// repeat across accounts, so callers must compare the account too. A
// profile-bound key is enforced by Silo itself: it answers 403 for any
// other X-Profile-Id.
type KeyOwner struct {
	UserID string
}

// Owner reads the key's account from GET /api/v2/account/me.
func (c *Client) Owner(ctx context.Context) (KeyOwner, error) {
	var out struct {
		ID json.RawMessage `json:"id"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v2/account/me", "", nil, nil, &out); err != nil {
		return KeyOwner{}, err
	}
	id := strings.Trim(string(out.ID), `" `)
	if id == "" || id == "null" {
		return KeyOwner{}, errors.New("silo: key owner unknown")
	}
	return KeyOwner{UserID: id}, nil
}

// Request is one media request as Silo lists it.
type Request struct {
	ID        string  `json:"id"`
	MediaType string  `json:"media_type"`
	TMDBID    int     `json:"tmdb_id"`
	Title     string  `json:"title"`
	Status    string  `json:"status"`
	State     string  `json:"state"`
	Outcome   string  `json:"outcome"`
	Seasons   []int64 `json:"seasons"`
	LastError string  `json:"last_error"` // only for administrators
}

// MyRequests lists the profile's requests, newest first (at most 500).
func (c *Client) MyRequests(ctx context.Context, profileID string) ([]Request, error) {
	var all []Request
	cursor := ""
	for i := 0; i < 10; i++ {
		q := url.Values{"limit": {"50"}} // Silo caps the page at 50
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var out struct {
			Items []Request `json:"items"`
			Page  struct {
				NextCursor string `json:"next_cursor"`
			} `json:"page"`
		}
		if err := c.do(ctx, http.MethodGet, "/api/v2/requests/mine", profileID, q, nil, &out); err != nil {
			return all, err
		}
		all = append(all, out.Items...)
		if out.Page.NextCursor == "" || len(out.Items) == 0 {
			break
		}
		cursor = out.Page.NextCursor
	}
	return all, nil
}

// Detail returns Silo's request detail document for a TMDB title, passed
// through unchanged for the page.
func (c *Client) Detail(ctx context.Context, profileID, mediaType string, tmdbID int) (json.RawMessage, error) {
	var out json.RawMessage
	err := c.do(ctx, http.MethodGet, "/api/v2/requests/detail/"+url.PathEscape(mediaType)+"/"+strconv.Itoa(tmdbID), profileID, nil, nil, &out)
	return out, err
}

// Search runs Silo's request search (TMDB), passed through for the page.
func (c *Client) Search(ctx context.Context, profileID, query, mediaType string) (json.RawMessage, error) {
	q := url.Values{"q": {query}}
	if mediaType != "" {
		q.Set("media_type", mediaType)
	}
	var out json.RawMessage
	err := c.do(ctx, http.MethodGet, "/api/v2/requests/search", profileID, q, nil, &out)
	return out, err
}

// CreateRequest is the body of POST /api/v2/requests.
type CreateRequest struct {
	MediaType  string  `json:"media_type"`
	TMDBID     int     `json:"tmdb_id"`
	TVDBID     int     `json:"tvdb_id,omitempty"` // only when TMDB lacks it
	Title      string  `json:"title"`
	Year       int     `json:"year,omitempty"`
	PosterPath string  `json:"poster_path,omitempty"`
	Seasons    []int64 `json:"seasons,omitempty"`
}

// Create files a request as the profile.
func (c *Client) Create(ctx context.Context, profileID string, body CreateRequest) (json.RawMessage, error) {
	var out json.RawMessage
	err := c.do(ctx, http.MethodPost, "/api/v2/requests", profileID, nil, body, &out)
	return out, err
}
