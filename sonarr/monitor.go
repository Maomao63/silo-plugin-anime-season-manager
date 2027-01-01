package sonarr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
)

// MonitorSeasons switches seasons of a series on, with all their episodes, and
// the series itself if it is off. Its other seasons then stay off too: they
// did nothing before and must not start downloading now. Seasons listed later
// are monitored from now on. Everything else in the series stays as it is.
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
	wasOff := string(doc["monitored"]) != "true"
	for _, sn := range seasons {
		if wasOff {
			sn["monitored"] = json.RawMessage("false")
		}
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
	doc["seasons"], doc["monitored"] = raw, json.RawMessage("true")
	doc["monitorNewItems"] = json.RawMessage(`"all"`)
	return expectOK(c.send(ctx, http.MethodPut, path, doc))
}

// UnmonitorEpisodes switches single episodes off.
func (c *Client) UnmonitorEpisodes(ctx context.Context, ids []int) error {
	return expectOK(c.send(ctx, http.MethodPut, "/api/v3/episode/monitor", map[string]any{"episodeIds": ids, "monitored": false}))
}

// SearchSeason lets Sonarr look for the monitored episodes of a season.
func (c *Client) SearchSeason(ctx context.Context, seriesID, season int) error {
	return expectOK(c.send(ctx, http.MethodPost, "/api/v3/command",
		map[string]any{"name": "SeasonSearch", "seriesId": seriesID, "seasonNumber": season}))
}

func expectOK(status int, _ []byte, err error) error {
	if err == nil && (status < 200 || status > 299) {
		err = fmt.Errorf("sonarr: http %d", status)
	}
	return err
}
