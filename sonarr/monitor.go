package sonarr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
)

// MonitorSeasons switches the given seasons of a series on, with all their
// episodes. Everything else in the series stays as it is.
func (c *Client) MonitorSeasons(ctx context.Context, seriesID int, numbers []int) error {
	path := "/api/v3/series/" + strconv.Itoa(seriesID)
	// Sonarr replaces the whole document, so send back the one it has now.
	var doc map[string]json.RawMessage
	if err := c.fetch(ctx, path, &doc); err != nil {
		return err
	}
	var seasons []map[string]json.RawMessage
	if err := json.Unmarshal(doc["seasons"], &seasons); err != nil {
		return fmt.Errorf("sonarr: decode: %w", err)
	}
	for _, sn := range seasons {
		for _, n := range numbers {
			if string(sn["seasonNumber"]) == strconv.Itoa(n) {
				sn["monitored"] = json.RawMessage("true")
			}
		}
	}
	raw, err := json.Marshal(seasons)
	if err != nil {
		return err
	}
	doc["seasons"] = raw
	body, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("sonarr: %w", err)
	}
	req.Header.Set("X-Api-Key", c.apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return errors.New("sonarr: request failed")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("sonarr: update: http %d", resp.StatusCode)
	}
	return nil
}
