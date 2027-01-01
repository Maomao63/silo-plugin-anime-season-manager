package main

import (
	"fmt"
	"html"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/Maomao63/silo-plugin-anime-season-manager/anilist"
	"github.com/Maomao63/silo-plugin-anime-season-manager/mapping"
	"github.com/Maomao63/silo-plugin-anime-season-manager/silo"
)

// Target is the TMDB title (and season) an anime most likely is.
type Target struct {
	MediaType string `json:"media_type"` // movie or series
	TMDBID    int    `json:"tmdb_id"`
	Season    int    `json:"season,omitempty"` // 0: unknown
	// Guessed is true when the season was inferred from a prequel and should
	// be confirmed in the dialog.
	Guessed bool   `json:"guessed"`
	Source  string `json:"source"` // liste, vorgaenger, sonarr, radarr or suche

	merged bool // TMDB keeps several TheTVDB seasons in this one
}

// Item is one card on the page.
type Item struct {
	AniListID   int      `json:"anilist_id"`
	MalID       int      `json:"mal_id,omitempty"`
	Title       string   `json:"title"`
	TitleRomaji string   `json:"title_romaji,omitempty"`
	Cover       string   `json:"cover"`
	Color       string   `json:"color,omitempty"`
	Genres      []string `json:"genres"`
	Format      string   `json:"format"`
	Episodes    int      `json:"episodes,omitempty"`
	Score       int      `json:"score,omitempty"`
	Start       string   `json:"start,omitempty"`
	Studio      string   `json:"studio,omitempty"`
	SiteURL     string   `json:"site_url,omitempty"`
	Description string   `json:"description,omitempty"`
	TitleNative string   `json:"title_native,omitempty"`
	Status      string   `json:"status,omitempty"`
	Year        int      `json:"year,omitempty"`
	Target      *Target  `json:"target"`
	// InLibrary: the movie, or the series as a whole, is in Silo's catalog.
	InLibrary bool `json:"in_library"`
	// Requested is the user-facing state of this profile's request for the
	// target (pending, approved, processing, partially_available, available),
	// or empty.
	// "in_sonarr" and "in_radarr" mean Sonarr or Radarr takes care of it,
	// requested through Silo or not.
	Requested string `json:"requested,omitempty"`
	// RequestFailed: the latest request ended in an error, RequestError is
	// Silo's reason if it gives one.
	RequestFailed bool   `json:"request_failed,omitempty"`
	RequestError  string `json:"request_error,omitempty"`

	// Direct: the title is requested through Sonarr, not Silo. Files and Total
	// are then the episodes of its season in Sonarr.
	Direct bool `json:"direct,omitempty"`
	Files  int  `json:"files,omitempty"`
	Total  int  `json:"total,omitempty"`

	// ArrURL is the title's page in Sonarr or Radarr, whichever ArrName says.
	// Only the account whose API key the plugin uses gets it.
	ArrURL  string `json:"arr_url,omitempty"`
	ArrName string `json:"arr_name,omitempty"`

	// Lookup tells why an item has no target, or that TMDB lists its series
	// but neither the new season nor a title of its own: "searching" (still being
	// looked up), "unlisted" (TMDB does not list it yet) or "unclear"
	// (similar titles, none certain). In direct mode also "special": TheTVDB
	// lists it under a series' specials, which are not requested.
	Lookup string `json:"lookup,omitempty"`

	// Queue is the title's state in the queue (see queue.go), or empty.
	Queue string `json:"queue,omitempty"`

	// sequel: AniList names a prequel, so a title match must be exact in
	// the year. tvdbID and tvdbSeason come from the mapping list.
	sequel     bool
	prequels   []int
	titles     []string // every AniList title, synonyms included
	tvdbID     int
	tvdbSeason int
	noSeason   bool // TMDB has no such season; look for a title of its own
	sonarrID   int  // of the series in Sonarr, for a guessed season
	sonarrMark string
	tvdbGuess  bool // from a prequel: the season is not certain
	// specialID: the series under whose specials (season 0) TheTVDB lists it,
	// after specialOffset others (0 also when the list does not say).
	specialID     int
	specialOffset int
}

// SeasonView is one season section of the page.
type SeasonView struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Items []Item `json:"items"`
}

// resolveTarget finds the TMDB title for an anime: from the mapping list
// directly, or from a direct prequel (next season of the same series).
func resolveTarget(m anilist.Media, entries map[int]mapping.Entry) *Target {
	if e, ok := entries[m.ID]; ok && e.HasTMDB() {
		if m.Format == "MOVIE" && len(e.TMDBMovies) > 0 || e.TMDBTV == 0 {
			return &Target{MediaType: "movie", TMDBID: e.TMDBMovies[0], Source: "list"}
		}
		season := e.TMDBSeason
		return &Target{MediaType: "series", TMDBID: e.TMDBTV, Season: season, Source: "list"}
	}
	if m.Format == "MOVIE" {
		// A film's prequel is usually the series; a request would be wrong.
		return nil
	}
	for _, prequel := range m.Prequels() {
		e, ok := entries[prequel]
		if !ok || e.TMDBTV == 0 {
			continue
		}
		t := &Target{MediaType: "series", TMDBID: e.TMDBTV, Guessed: true, Source: "prequel"}
		switch {
		case m.Format == "SPECIAL" || m.Format == "OVA":
			// Not a season of its own; the season stays unknown.
		case e.TMDBSeason > 0 && e.TMDBSeason < e.TVDBSeason:
			// TMDB keeps several seasons in one, so also the next.
			t.Season, t.merged = e.TMDBSeason, true
		case e.TMDBSeason > 0:
			t.Season = e.TMDBSeason + 1
		}
		return t
	}
	return nil
}

func buildItem(m anilist.Media, entries map[int]mapping.Entry) Item {
	item := Item{
		AniListID:   m.ID,
		MalID:       m.IDMal,
		Title:       m.DisplayTitle(),
		Cover:       m.Cover.ExtraLarge,
		Color:       m.Cover.Color,
		Genres:      m.Genres,
		Format:      m.Format,
		Episodes:    m.Episodes,
		Score:       m.Score,
		SiteURL:     m.SiteURL,
		Description: cleanDescription(m.Description),
		TitleNative: m.Title.Native,
		Status:      m.Status,
		Year:        m.StartDate.Year,
		Target:      resolveTarget(m, entries),
	}
	item.prequels = m.Prequels()
	item.sequel = len(item.prequels) > 0
	item.titles = append([]string{m.Title.English, m.Title.Romaji, m.Title.Native}, m.Synonyms...)
	if m.Format != "MOVIE" {
		item.tvdbID, item.tvdbSeason, _ = tvdbTarget(m, entries)
		item.tvdbGuess = item.tvdbID > 0 && entries[m.ID].TVDBID == 0
		if e := entries[m.ID]; e.Special {
			item.specialID, item.specialOffset = e.TVDBID, e.TVDBOffset
		}
	}
	if item.Genres == nil {
		item.Genres = []string{}
	}
	if item.Cover == "" {
		item.Cover = m.Cover.Large
	}
	if m.Title.Romaji != "" && m.Title.Romaji != item.Title {
		item.TitleRomaji = m.Title.Romaji
	}
	if m.StartDate.Year > 0 && m.StartDate.Month > 0 {
		item.Start = fmt.Sprintf("%04d-%02d", m.StartDate.Year, m.StartDate.Month)
		if m.StartDate.Day > 0 {
			item.Start += fmt.Sprintf("-%02d", m.StartDate.Day)
		}
	}
	if len(m.Studios.Nodes) > 0 {
		item.Studio = m.Studios.Nodes[0].Name
	}
	return item
}

// requestKey identifies a request target.
func requestKey(mediaType string, tmdbID int) string {
	return mediaType + ":" + strconv.Itoa(tmdbID)
}

// applyRequests marks items the profile already asked for. A series only
// counts as requested when a request names its target season: with the
// season unknown, or a whole-series request from long ago, the item stays
// requestable and the dialog decides from Silo's per-season state.
func applyRequests(items []Item, requests []silo.Request) {
	byKey := map[string][]silo.Request{}
	latest := map[string]silo.Request{} // requests come newest first
	for _, r := range requests {
		key := requestKey(r.MediaType, r.TMDBID)
		if _, ok := latest[key]; !ok {
			latest[key] = r
		}
		if r.Outcome != "" && r.Outcome != "active" {
			// Declined, failed or cancelled requests do not block a new one.
			continue
		}
		byKey[key] = append(byKey[key], r)
	}
	for i := range items {
		t := items[i].Target
		if t == nil {
			continue
		}
		if r := latest[requestKey(t.MediaType, t.TMDBID)]; r.Outcome == "failed" &&
			(t.MediaType == "movie" || t.Season <= 0 || len(r.Seasons) == 0 || containsSeason(r.Seasons, t.Season)) {
			items[i].RequestFailed, items[i].RequestError = true, r.LastError
		}
		for _, r := range byKey[requestKey(t.MediaType, t.TMDBID)] {
			if t.MediaType == "series" && (t.Season <= 0 || !containsSeason(r.Seasons, t.Season)) {
				continue
			}
			items[i].Requested = firstNonEmpty(r.State, r.Status, "pending")
			break
		}
	}
}

func containsSeason(seasons []int64, s int) bool {
	for _, v := range seasons {
		if int(v) == s {
			return true
		}
	}
	return false
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// presenceIDs groups the TMDB IDs of items by Silo presence media type.
func presenceIDs(items []Item) map[string][]string {
	seen := map[string]bool{}
	out := map[string][]string{}
	for _, it := range items {
		if it.Target == nil {
			continue
		}
		kind := "tv"
		if it.Target.MediaType == "movie" {
			kind = "movie"
		}
		id := strconv.Itoa(it.Target.TMDBID)
		if seen[kind+id] {
			continue
		}
		seen[kind+id] = true
		out[kind] = append(out[kind], id)
	}
	for k := range out {
		sort.Strings(out[k])
	}
	return out
}

var (
	reBreak = regexp.MustCompile(`(?i)<br\s*/?>`)
	reTag   = regexp.MustCompile(`<[^>]*>`)
	reBlank = regexp.MustCompile(`\n{3,}`)
)

// cleanDescription turns AniList's description (may contain <br>, <i>
// and HTML entities even with asHtml: false) into plain text.
func cleanDescription(s string) string {
	s = reBreak.ReplaceAllString(s, "\n")
	s = reTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "\r", "")
	s = reBlank.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}
