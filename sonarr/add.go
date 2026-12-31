package sonarr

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
)

// This file adds series; monitor.go holds the only other calls that change
// anything in Sonarr.

// ErrExists means Sonarr already has the series.
var ErrExists = errors.New("sonarr: series already exists")

// ErrUnknown means TheTVDB does not list the ID (any more).
var ErrUnknown = errors.New("sonarr: unknown TheTVDB ID")

// AddError is Sonarr's own reason for not adding a series.
type AddError struct {
	Status int
	Reason string // may be empty
}

func (e *AddError) Error() string {
	return fmt.Sprintf("sonarr: add: http %d: %s", e.Status, e.Reason)
}

// Profile is a quality profile.
type Profile struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// QualityProfiles lists Sonarr's quality profiles.
func (c *Client) QualityProfiles(ctx context.Context) ([]Profile, error) {
	var out []Profile
	err := c.fetch(ctx, "/api/v3/qualityprofile", &out)
	return out, err
}

// RootFolders lists the paths of Sonarr's root folders.
func (c *Client) RootFolders(ctx context.Context) ([]string, error) {
	var raw []struct {
		Path string `json:"path"`
	}
	err := c.fetch(ctx, "/api/v3/rootfolder", &raw)
	var out []string
	for _, r := range raw {
		out = append(out, r.Path)
	}
	return out, err
}

// LookupID finds the series with exactly this TheTVDB ID.
func (c *Client) LookupID(ctx context.Context, tvdbID int) (Series, error) {
	list, err := c.Lookup(ctx, "tvdb:"+strconv.Itoa(tvdbID))
	if err != nil {
		return Series{}, err
	}
	for _, s := range list {
		if s.TVDBID == tvdbID {
			return s, nil
		}
	}
	return Series{}, ErrUnknown
}

// AddOptions says how a series is added.
type AddOptions struct {
	QualityProfileID int
	RootFolder       string
	Seasons          []int // monitored; all others are not
	Search           bool  // look for the episodes at once
}

// Add adds a series by its TheTVDB ID. It never changes one that exists.
func (c *Client) Add(ctx context.Context, tvdbID int, o AddOptions) error {
	// Sonarr wants its own lookup document back, with the choices filled in.
	var found []map[string]json.RawMessage
	term := url.Values{"term": {"tvdb:" + strconv.Itoa(tvdbID)}}.Encode()
	if err := c.fetch(ctx, "/api/v3/series/lookup?"+term, &found); err != nil {
		return err
	}
	var doc map[string]json.RawMessage
	for _, d := range found {
		if string(d["tvdbId"]) == strconv.Itoa(tvdbID) {
			doc = d
			break
		}
	}
	if doc == nil {
		return ErrUnknown
	}
	if id := string(doc["id"]); id != "" && id != "0" && id != "null" {
		return ErrExists
	}
	var seasons []map[string]any
	if raw := doc["seasons"]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &seasons); err != nil {
			return fmt.Errorf("sonarr: decode: %w", err)
		}
	}
	for _, sn := range seasons {
		n, _ := sn["seasonNumber"].(float64)
		sn["monitored"] = false
		for _, want := range o.Seasons {
			if int(n) == want {
				sn["monitored"] = true
			}
		}
	}
	delete(doc, "id")
	delete(doc, "path") // Sonarr names the folder itself
	for key, value := range map[string]any{
		"qualityProfileId": o.QualityProfileID,
		"rootFolderPath":   o.RootFolder,
		"seriesType":       "standard",
		"seasonFolder":     true,
		"monitored":        true,
		"monitorNewItems":  "none",
		"seasons":          seasons,
		// "skip" leaves the episodes as their season says.
		"addOptions": map[string]any{"monitor": "skip", "searchForMissingEpisodes": o.Search},
	} {
		raw, err := json.Marshal(value)
		if err != nil {
			return err
		}
		doc[key] = raw
	}
	status, raw, err := c.send(ctx, http.MethodPost, "/api/v3/series", doc)
	if err != nil || status == http.StatusCreated || status == http.StatusOK {
		return err
	}
	var problems []struct {
		Message string `json:"errorMessage"`
		Code    string `json:"errorCode"`
	}
	addErr := &AddError{Status: status}
	if json.Unmarshal(raw, &problems) == nil && len(problems) > 0 {
		if problems[0].Code == "SeriesExistsValidator" {
			return ErrExists
		}
		addErr.Reason = problems[0].Message
	}
	return addErr
}

// send sends a JSON document and returns the status and the start of the answer.
func (c *Client) send(ctx context.Context, method, path string, doc any) (int, []byte, error) {
	body, err := json.Marshal(doc)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, fmt.Errorf("sonarr: %w", err)
	}
	req.Header.Set("X-Api-Key", c.apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, errors.New("sonarr: request failed")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, raw, nil
}
