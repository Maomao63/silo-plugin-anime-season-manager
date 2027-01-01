package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Maomao63/silo-plugin-anime-season-manager/sonarr"
)

// Berserk of Gluttony: AniList knows only the month of season 2, and TheTVDB
// lists one episode "TBA" without a date.
func TestAnnouncedSequel(t *testing.T) {
	const (
		tba    = `[{"seasonNumber":1,"episodeNumber":1,"airDate":"2023-10-01","hasFile":true,"monitored":true},{"seasonNumber":2,"episodeNumber":1,"monitored":true}]`
		second = `,{"seasonNumber":2,"monitored":true,"statistics":{"episodeFileCount":0,"totalEpisodeCount":1}}`
		lib    = `[{"id":9,"tvdbId":486194,"title":"Boushoku no Berserk","titleSlug":"b","year":2023,"monitored":true,"monitorNewItems":"all","seasons":[{"seasonNumber":1,"monitored":true,"statistics":{"episodeFileCount":12,"totalEpisodeCount":12}}` + second + `]}]`
	)
	none := strings.Replace(lib, `"all"`, `"none"`, 1)
	for name, c := range map[string]struct {
		library, episodes, requested, lookup string
		total                                int
	}{
		"season on":                 {none, tba, "in_sonarr", "", 12},
		"season off":                {strings.Replace(none, `2,"monitored":true`, `2,"monitored":false`, 1), tba, "", "", 1},
		"series off":                {strings.Replace(lib, `"year":2023,"monitored":true`, `"year":2023,"monitored":false`, 1), tba, "", "", 1},
		"not listed, Sonarr takes":  {strings.Replace(lib, second, "", 1), tba, "in_sonarr", "", 12},
		"not listed, Sonarr leaves": {strings.Replace(none, second, "", 1), tba, "", "unlisted", 0},
		"season 2 is an older one":  {none, strings.Replace(tba, `"seasonNumber":2,`, `"seasonNumber":2,"airDate":"2025-01-05",`, 1), "", "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := requestServer(t, addOn)
			f.media = `{"id":5,"format":"TV","status":"NOT_YET_RELEASED","episodes":12,"title":{"romaji":"Boushoku no Berserk 2nd Season"},"startDate":{"year":2027,"month":1},"relations":{"edges":[{"relationType":"PREQUEL","node":{"id":1,"type":"ANIME","format":"TV"}}]}}`
			f.mapping = `[{"anilist_id":1,"tvdb_id":486194,"season":{"tvdb":1}}]`
			f.lookup = `[]`
			f.library, f.episodes = c.library, c.episodes
			it, _ := nextItem(t, s)
			if it.Requested != c.requested || it.Lookup != c.lookup || it.Files != 0 || it.Total != c.total {
				t.Errorf("%q %q %d/%d", it.Requested, it.Lookup, it.Files, it.Total)
			}
		})
	}
}

// Whichever season the title is: if Sonarr takes care of all, also of this one.
func TestSequelOfAFullyMonitoredSeries(t *testing.T) {
	sr := sonarr.Series{ID: 1, TVDBID: 4, Title: "X", Monitored: true, NewSeasons: true, Seasons: []sonarr.SeasonStats{{Number: 1, Monitored: true}, {Number: 2, Monitored: true}}}
	state := func(format string) string {
		it := &Item{AniListID: 1, Format: format, Title: "Y", sequel: true, tvdbID: 4, sonarrID: 1}
		applyDirect([]*Item{it}, map[int]sonarr.Series{4: sr}, map[int]sonarrProof{1: {}})
		return it.Requested
	}
	if got := state("TV"); got != "in_sonarr" {
		t.Errorf("all on: %q", got)
	}
	if got := state("OVA"); got != "" {
		t.Errorf("OVA: %q", got)
	}
	sr.Seasons[1].Monitored = false
	if got := state("TV"); got != "" {
		t.Errorf("one off: %q", got)
	}
}

// Through Silo, too, a season Sonarr will take by itself is not offered.
func TestNewSeasonThroughSilo(t *testing.T) {
	for _, takes := range []bool{true, false} {
		sr := sonarr.Series{TVDBID: 4, Monitored: true, NewSeasons: takes, Seasons: []sonarr.SeasonStats{{Number: 1, Monitored: true}}}
		it := &Item{Format: "TV", InLibrary: true, sequel: true, tvdbID: 4, tvdbSeason: 2, tvdbGuess: true}
		waits := &Item{Format: "TV", Requested: "pending", sequel: true, tvdbID: 4, tvdbSeason: 2, tvdbGuess: true}
		applySonarr([]*Item{it, waits}, map[int]sonarr.Series{4: sr}, nil)
		if (it.Requested == "in_sonarr") != takes || waits.Requested != "pending" {
			t.Errorf("takes %v: %q %q", takes, it.Requested, waits.Requested)
		}
	}
}

// Which seasons may pass for the title's own without an episode on its start day.
func TestGuessFits(t *testing.T) {
	for _, c := range []struct {
		format, start string
		year          int
		air           []string
		want          bool
	}{
		{"TV", "2027-04", 2027, []string{""}, true},
		{"TV", "2027-04", 2027, []string{"", "2027-04-28", "2027-09-20"}, true},
		{"TV", "2027-04", 2027, []string{"2025-04-05"}, false},
		{"TV", "2027-04", 2027, []string{"2027-10-05"}, false},
		{"TV_SHORT", "2027-01-10", 2027, []string{"2027-07-05"}, false},
		{"TV", "", 2027, []string{"2027-10-05"}, true},
		{"TV", "", 2027, []string{"2025-10-05"}, false},
		{"TV", "", 0, []string{"2027-10-05"}, false},
		{"TV", "", 0, nil, true},
		{"OVA", "2027-04", 2027, []string{""}, false},
	} {
		it := &Item{Format: c.format, Start: c.start, Year: c.year, tvdbID: 4, tvdbSeason: 2, tvdbGuess: true}
		var eps []sonarr.Episode
		for _, d := range c.air {
			eps = append(eps, sonarr.Episode{Season: 2, AirDate: d})
		}
		if got := guessFits(it, eps); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

// A second part may join a season that is off: Sonarr would not load it.
func TestPartOfASeasonThatIsOff(t *testing.T) {
	sr := sonarr.Series{ID: 1, TVDBID: 4, Title: "X", Monitored: true, NewSeasons: true, Seasons: []sonarr.SeasonStats{{Number: 1}}}
	for title, want := range map[string]string{"Y Part 2": "", "Y 2nd Season": "in_sonarr"} {
		item := func() *Item {
			return &Item{AniListID: 1, Format: "TV", Title: title, sequel: true, tvdbID: 4, tvdbSeason: 2, tvdbGuess: true, sonarrID: 1}
		}
		direct, silo, unread := item(), item(), item()
		library, proofs := map[int]sonarr.Series{4: sr}, map[int]sonarrProof{1: {}}
		applyDirect([]*Item{direct}, library, proofs)
		applySonarr([]*Item{silo}, library, proofs)
		applySonarr([]*Item{unread}, library, nil)
		if direct.Requested != want || silo.Requested != want || unread.Requested != "" {
			t.Errorf("%s: %q %q %q", title, direct.Requested, silo.Requested, unread.Requested)
		}
	}
}

// The dialog must not say "nothing to do" when the card offers a request.
func TestDialogAgreesWithTheCard(t *testing.T) {
	const lib = `[{"id":9,"tvdbId":486194,"title":"X","year":2023,"monitored":true,"monitorNewItems":"all","seasons":[{"seasonNumber":1,"monitored":true}]}]`
	for name, c := range map[string]struct {
		format, library string
		taken, can      bool
	}{
		"taken":     {"TV", lib, true, false},
		"not taken": {"TV", strings.Replace(lib, `"all"`, `"none"`, 1), false, true},
		"OVA":       {"OVA", lib, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := requestServer(t, addOn)
			f.media = `{"id":5,"format":"` + c.format + `","status":"NOT_YET_RELEASED","title":{"romaji":"Y"},"startDate":{"year":2027,"month":1},"relations":{"edges":[{"relationType":"PREQUEL","node":{"id":1,"type":"ANIME","format":"TV"}}]}}`
			f.mapping = `[{"anilist_id":1,"tvdb_id":486194,"season":{"tvdb":1}}]`
			f.lookup, f.library = `[]`, c.library
			it, _ := nextItem(t, s)
			code, out := call(t, s, "GET", "/api/series?anilist_id=5", "")
			if code != http.StatusOK || out["missing"] != true || out["taken"] != c.taken || out["can_take"] != c.can || (it.Requested == "in_sonarr") != c.taken {
				t.Errorf("%d %v, card %q", code, out, it.Requested)
			}
		})
	}
}

// A season TheTVDB does not list yet: only the switch for new ones is set.
func TestRequestNewSeasons(t *testing.T) {
	const body = `{"anilist_id":5,"tvdb_id":486194,"new_seasons":true}`
	const lib = `[{"id":9,"tvdbId":486194,"title":"X","year":2023,"monitored":true,"monitorNewItems":"none","seasons":[{"seasonNumber":0,"monitored":false},{"seasonNumber":1,"monitored":true}]}]`
	for name, c := range map[string]struct {
		format, library, body string
		ok                    bool
	}{
		"set":          {"TV", lib, body, true},
		"already set":  {"TV", strings.Replace(lib, `"none"`, `"all"`, 1), body, false},
		"OVA":          {"OVA", lib, body, false},
		"series off":   {"TV", strings.Replace(lib, `"year":2023,"monitored":true`, `"year":2023,"monitored":false`, 1), body, false},
		"with seasons": {"TV", lib, `{"anilist_id":5,"tvdb_id":486194,"seasons":[1],"new_seasons":true}`, false},
		"as a link":    {"TV", lib, `{"anilist_id":5,"tvdb_id":486194,"link":true,"new_seasons":true}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := requestServer(t, addOn)
			f.media = `{"id":5,"format":"` + c.format + `","status":"NOT_YET_RELEASED","title":{"romaji":"Y"},"startDate":{"year":2027,"month":1},"relations":{"edges":[{"relationType":"PREQUEL","node":{"id":1,"type":"ANIME","format":"TV"}}]}}`
			f.mapping = `[{"anilist_id":1,"tvdb_id":486194,"season":{"tvdb":1}}]`
			f.lookup, f.library = `[]`, c.library
			code, out := call(t, s, "POST", "/api/series", c.body)
			if !c.ok {
				if code < 400 || len(f.updates)+len(f.adds)+len(f.commands) != 0 {
					t.Errorf("%d %v %v", code, out, f.updates)
				}
				return
			}
			if code != http.StatusCreated || out["state"] != "in_sonarr" || len(f.updates) != 1 || len(f.commands) != 0 {
				t.Fatalf("%d %v %v %v", code, out, f.updates, f.commands)
			}
			if sn := seasonsSent(t, f.updates[0]); sn[0] || !sn[1] || !strings.Contains(f.updates[0], `"monitorNewItems":"all"`) {
				t.Errorf("%s", f.updates[0])
			}
		})
	}
}
