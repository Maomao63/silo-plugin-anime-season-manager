package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Maomao63/silo-plugin-anime-season-manager/mapping"
	"github.com/Maomao63/silo-plugin-anime-season-manager/sonarr"
)

// Three specials, listed as episodes 2 to 4 of season 0. Episode 1 is an OVA
// from years before, episode 5 a special of another title.
const (
	specialMedia = `{"id":5,"format":"SPECIAL","status":"FINISHED","episodes":3,"title":{"english":"X Special Episodes"},"startDate":{"year":2027,"month":1,"day":5},
		"relations":{"edges":[{"relationType":"PREQUEL","node":{"id":4,"type":"ANIME"}}]}}`
	specialMapping = `[{"anilist_id":4,"tvdb_id":486194,"season":{"tvdb":2}},{"anilist_id":5,"tvdb_id":486194,"season":{"tvdb":0,"tmdb":0},"episode_offset":{"tvdb":1}}]`
	specialLibrary = `[{"id":9,"tvdbId":486194,"title":"X","titleSlug":"x","monitored":true,"seasons":[
		{"seasonNumber":0,"monitored":true,"statistics":{"episodeFileCount":4,"totalEpisodeCount":5}},
		{"seasonNumber":1,"monitored":true,"statistics":{"episodeFileCount":12,"totalEpisodeCount":12}},
		{"seasonNumber":2,"monitored":false,"statistics":{"episodeFileCount":0,"totalEpisodeCount":12}}]}]`
	specialEpList = `[{"id":1,"seasonNumber":0,"episodeNumber":1,"airDate":"2024-03-15","monitored":true,"hasFile":true},
		{"id":2,"seasonNumber":0,"episodeNumber":2,"airDate":"2027-01-05","monitored":true,"hasFile":true},
		{"id":3,"seasonNumber":0,"episodeNumber":3,"airDate":"2027-01-05","monitored":true,"hasFile":true},
		{"id":4,"seasonNumber":0,"episodeNumber":4,"airDate":"2027-01-05","monitored":true,"hasFile":true},
		{"id":5,"seasonNumber":0,"episodeNumber":5,"airDate":"2027-02-01","monitored":false,"hasFile":false},
		{"id":6,"seasonNumber":1,"episodeNumber":1,"airDate":"2023-07-05","monitored":true,"hasFile":true}]`
)

func specialServer(t *testing.T) (*server, *requestFixture) {
	t.Helper()
	s, f := requestServer(t, addOn)
	f.media, f.mapping, f.library, f.episodes = specialMedia, specialMapping, specialLibrary, specialEpList
	f.detail = ""
	return s, f
}

func TestParseSpecials(t *testing.T) {
	got, err := mapping.Parse(strings.NewReader(`[
		{"anilist_id":1,"tvdb_id":7,"season":{"tvdb":0},"episode_offset":{"tvdb":1}},
		{"anilist_id":2,"tvdb_id":7,"season":{"tmdb":1}},
		{"anilist_id":3,"tvdb_id":7},
		{"anilist_id":4,"tvdb_id":7,"season":{"tvdb":1},"episode_offset":{"tvdb":12}},
		{"anilist_id":5,"season":{"tvdb":0}}]`))
	if err != nil {
		t.Fatal(err)
	}
	if !got[1].Special || got[1].TVDBOffset != 1 {
		t.Errorf("special: %+v", got[1])
	}
	for _, id := range []int{2, 3, 4, 5} {
		if got[id].Special {
			t.Errorf("no special: %+v", got[id])
		}
	}
}

// Which episodes of season 0 a special is.
func TestSpecialEpisodes(t *testing.T) {
	ep := func(n int, date string, file, on bool) sonarr.Episode {
		return sonarr.Episode{Number: n, AirDate: date, HasFile: file, Monitored: on}
	}
	list := []sonarr.Episode{
		ep(5, "2027-02-01", false, false), ep(4, "2027-01-05", false, true), ep(3, "2027-01-05", true, false),
		ep(2, "2027-01-05", true, true), ep(1, "2024-03-15", true, true),
		{Season: 1, Number: 2, AirDate: "2027-01-05"},
	}
	for name, c := range map[string]struct {
		offset, count, from, files int
		start                      string
		on                         bool
	}{
		"by the list":            {1, 3, 2, 2, "2027-01-05", true},
		"by the day":             {0, 3, 2, 2, "2027-01-05", true},
		"list out of date":       {0 + 4, 3, 2, 2, "2027-01-05", true},
		"day unknown":            {1, 3, 2, 2, "2027-01", true},
		"neither":                {0, 3, 0, 0, "2026-06-01", false},
		"more than listed":       {3, 3, 4, 0, "2027-01-05", false},
		"episode count unknown":  {1, 0, 2, 1, "2027-01-05", false},
		"first special":          {0, 1, 1, 1, "2024-03-15", false},
		"one missing and off":    {4, 1, 5, 0, "2027-02-01", false},
		"one missing but wanted": {3, 1, 4, 0, "2027-01-05", true},
	} {
		t.Run(name, func(t *testing.T) {
			it := &Item{Start: c.start, Episodes: c.count, specialID: 1, specialOffset: c.offset}
			if got := specialEpisodes(it, list); got.from != c.from || got.files != c.files || got.wanted != c.on {
				t.Errorf("%+v", got)
			}
		})
	}
}

// The card shows the state of the special's own episodes.
func TestSpecialState(t *testing.T) {
	oneOpen := strings.Replace(specialEpList, `"airDate":"2027-01-05","monitored":true,"hasFile":true},
		{"id":5`, `"airDate":"2027-01-05","monitored":true,"hasFile":false},
		{"id":5`, 1)
	for name, c := range map[string]struct {
		library, episodes, requested, lookup string
		files, total                         int
	}{
		"all there":     {specialLibrary, specialEpList, "available", "", 3, 3},
		"one wanted":    {specialLibrary, oneOpen, "in_sonarr", "", 2, 3},
		"one off":       {specialLibrary, strings.Replace(oneOpen, `"monitored":true,"hasFile":false`, `"monitored":false,"hasFile":false`, 1), "", "special", 2, 3},
		"series off":    {strings.Replace(specialLibrary, `"monitored":true`, `"monitored":false`, 1), oneOpen, "", "special", 2, 3},
		"not listed":    {specialLibrary, `[]`, "", "special", 0, 0},
		"not in Sonarr": {`[]`, `[]`, "", "special", 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := specialServer(t)
			f.library, f.episodes = c.library, c.episodes
			it, _ := nextItem(t, s)
			if it.Requested != c.requested || it.Lookup != c.lookup || it.Files != c.files || it.Total != c.total {
				t.Errorf("%q %q %d/%d", it.Requested, it.Lookup, it.Files, it.Total)
			}
		})
	}
}

// A special that was there is checked again: its file may be gone.
func TestSpecialIsCheckedAgain(t *testing.T) {
	s, f := specialServer(t)
	if it, _ := nextItem(t, s); it.Requested != "available" {
		t.Fatalf("%+v", it)
	}
	f.mu.Lock()
	f.episodes = strings.ReplaceAll(specialEpList, `"hasFile":true`, `"hasFile":false`)
	f.mu.Unlock()
	later := s.now().Add(time.Hour)
	s.now = func() time.Time { return later }
	if it, _ := nextItem(t, s); it.Requested != "in_sonarr" || it.Files != 0 {
		t.Errorf("%+v", it)
	}
}

// The dialog says what the title is and offers none of the regular seasons.
func TestSpecialDialog(t *testing.T) {
	s, f := specialServer(t)
	code, out := call(t, s, "GET", "/api/series?anilist_id=5", "")
	sp, _ := out["special"].(map[string]any)
	if code != http.StatusOK || out["missing"] != false || len(out["seasons"].([]any)) != 0 || sp == nil ||
		sp["from"] != float64(2) || sp["files"] != float64(3) || sp["total"] != float64(3) {
		t.Errorf("%d %v", code, out)
	}
	for _, body := range []string{
		`{"anilist_id":5,"tvdb_id":486194,"seasons":[2]}`,
		`{"anilist_id":5,"tvdb_id":486194,"seasons":[2],"link":true}`,
	} {
		if code, out := call(t, s, "POST", "/api/series", body); code != http.StatusConflict || len(f.updates)+len(f.commands) != 0 {
			t.Errorf("%s: %d %v", body, code, out)
		}
	}
}

// 0.10.1 offered the regular seasons, so one of them may be remembered. Another
// series picked by hand still counts. Through Silo nothing changes.
func TestSpecialAndPicks(t *testing.T) {
	apply := func(s *server, m savedMatch, target *Target) *Item {
		it := &Item{AniListID: 5, Format: "ONA", tvdbID: 4, specialID: 4, specialOffset: 1, Target: target}
		s.res.matches = map[int]savedMatch{5: m}
		s.applyMatches([]*Item{it}, arrLists{})
		return it
	}
	same, other := savedMatch{MediaType: "series", PickedTVDB: 4, PickedSeason: 2}, savedMatch{MediaType: "series", PickedTVDB: 7, PickedSeason: 1}
	own, guessed := savedMatch{MediaType: "series", TMDBID: 70, TVDBID: 7, Season: 1}, &Target{MediaType: "series", TMDBID: 40, Guessed: true}
	direct, _ := requestServer(t, addOn)
	silo, _ := requestServer(t, nil)
	for name, c := range map[string]struct {
		s            *server
		m            savedMatch
		target       *Target
		tvdb, season int
		special      bool
	}{
		"old pick":             {direct, same, nil, 4, 0, true},
		"another series":       {direct, other, nil, 7, 1, false},
		"own title":            {direct, own, guessed, 4, 0, true},
		"old pick, Silo":       {silo, same, nil, 4, 2, true},
		"own title, Silo":      {silo, own, guessed, 7, 1, false},
		"another series, Silo": {silo, other, nil, 7, 1, false},
	} {
		if it := apply(c.s, c.m, c.target); it.tvdbID != c.tvdb || it.tvdbSeason != c.season || it.special() != c.special {
			t.Errorf("%s: %+v", name, it)
		}
	}
}

// After a wrong pick the way back to the special's series stays open, and its
// regular seasons stay out of reach.
func TestSpecialAfterAWrongPick(t *testing.T) {
	s, f := specialServer(t)
	f.library = strings.Replace(specialLibrary, `}]}]`, `}]},{"id":10,"tvdbId":77,"title":"B","titleSlug":"b","monitored":true,"seasons":[{"seasonNumber":1,"monitored":true}]}]`, 1)
	link := func(body string) int {
		code, _ := call(t, s, "POST", "/api/series", body)
		return code
	}
	if code := link(`{"anilist_id":5,"tvdb_id":77,"seasons":[1],"link":true}`); code != http.StatusOK {
		t.Fatal(code)
	}
	if it, _ := nextItem(t, s); it.Requested == "available" {
		t.Fatalf("pick ignored: %+v", it)
	}
	if _, out := call(t, s, "GET", "/api/series?anilist_id=5&tvdb_id=486194", ""); out["special"] == nil || len(out["seasons"].([]any)) != 0 {
		t.Errorf("%v", out)
	}
	if code := link(`{"anilist_id":5,"tvdb_id":486194,"seasons":[2]}`); code != http.StatusConflict || len(f.updates) != 0 {
		t.Errorf("season 2: %d %v", code, f.updates)
	}
	if code := link(`{"anilist_id":5,"tvdb_id":486194,"seasons":[0],"link":true}`); code != http.StatusOK {
		t.Errorf("way back: %d", code)
	}
	if it, _ := nextItem(t, s); it.Requested != "available" || it.Total != 3 {
		t.Errorf("%+v", it)
	}
	// Season 0 is no season of any other series.
	if code := link(`{"anilist_id":5,"tvdb_id":77,"seasons":[0],"link":true}`); code < 400 {
		t.Errorf("specials of another series: %d", code)
	}
}

// The dialog agrees with the card without an episode count, and tells episodes
// that are switched off from those that are not listed yet.
func TestSpecialDialogDetails(t *testing.T) {
	one := `[{"id":2,"seasonNumber":0,"episodeNumber":2,"airDate":"2027-01-05","monitored":true,"hasFile":%}]`
	for name, c := range map[string]struct {
		media, file     string
		wanted, waiting bool
		total           float64
	}{
		"no episode count": {strings.Replace(specialMedia, `"episodes":3`, `"episodes":null`, 1), "false", true, false, 0},
		"rest not listed":  {specialMedia, "true", false, true, 3},
	} {
		s, f := specialServer(t)
		f.media, f.episodes = c.media, strings.Replace(one, "%", c.file, 1)
		_, out := call(t, s, "GET", "/api/series?anilist_id=5", "")
		sp, _ := out["special"].(map[string]any)
		if sp == nil || sp["wanted"] != c.wanted || sp["waiting"] != c.waiting || sp["total"] != c.total {
			t.Errorf("%s: %v", name, sp)
		}
	}
}

// The card follows Sonarr at once: a change there shows in the next answer,
// and as long as nothing changes the episodes are not read again and again.
func TestSpecialFollowsSonarr(t *testing.T) {
	s, f := specialServer(t)
	now := s.now()
	s.now = func() time.Time { return now }
	set := func(library, episodes string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.library, f.episodes = library, episodes
	}
	empty := strings.ReplaceAll(strings.ReplaceAll(specialEpList, `"hasFile":true`, `"hasFile":false`), `"monitored":true`, `"monitored":false`)
	set(strings.Replace(specialLibrary, `"episodeFileCount":4`, `"episodeFileCount":0`, 1), empty)
	if it, _ := nextItem(t, s); it.Lookup != "special" || it.Files != 0 || it.Total != 3 {
		t.Fatalf("%+v", it)
	}
	now = now.Add(15 * time.Second)
	if nextItem(t, s); f.reads != 1 {
		t.Errorf("read %d times without a change", f.reads)
	}
	set(specialLibrary, specialEpList)
	now = now.Add(15 * time.Second)
	if it, _ := nextItem(t, s); it.Requested != "available" || it.Files != 3 {
		t.Errorf("after the download: %+v", it)
	}
	// Switching an episode off that has not aired changes no number.
	set(specialLibrary, empty)
	now = now.Add(61 * time.Second)
	if it, _ := nextItem(t, s); it.Lookup != "special" {
		t.Errorf("after a minute: %+v", it)
	}
}

// AniList names no episode count yet, but the episode is there.
func TestSpecialThereWithoutACount(t *testing.T) {
	s, f := specialServer(t)
	f.media = strings.Replace(specialMedia, `"episodes":3`, `"episodes":null`, 1)
	if it, _ := nextItem(t, s); it.Requested != "in_sonarr" || it.Total != 0 {
		t.Errorf("%+v", it)
	}
	_, out := call(t, s, "GET", "/api/series?anilist_id=5", "")
	if sp, _ := out["special"].(map[string]any); sp == nil || sp["files"] != float64(1) || sp["wanted"] != false {
		t.Errorf("%v", out)
	}
}

// The dialog reads Sonarr afresh; the card must not fall behind it.
func TestCardFollowsTheDialog(t *testing.T) {
	s, f := specialServer(t)
	f.library = strings.Replace(specialLibrary, `"episodeFileCount":4`, `"episodeFileCount":0`, 1)
	f.episodes = strings.ReplaceAll(specialEpList, `"hasFile":true`, `"hasFile":false`)
	if it, _ := nextItem(t, s); it.Files != 0 {
		t.Fatalf("%+v", it)
	}
	f.mu.Lock()
	f.library, f.episodes = specialLibrary, specialEpList
	f.mu.Unlock()
	call(t, s, "GET", "/api/series?anilist_id=5", "")
	if it, _ := nextItem(t, s); it.Requested != "available" {
		t.Errorf("%+v", it)
	}
}

// The open page asks every 15 seconds. That must stay cheap.
func TestPollingIsCheap(t *testing.T) {
	s, f := specialServer(t) // without a TMDB title
	now := s.now()
	s.now = func() time.Time { return now }
	nextItem(t, s)
	searches := f.searches
	now = now.Add(61 * time.Second)
	if nextItem(t, s); f.reads != 2 || f.searches != searches {
		t.Errorf("episodes read %d times, searched %d and then %d times", f.reads, searches, f.searches)
	}
	reads := f.mineReads
	now = now.Add(15 * time.Second)
	if nextItem(t, s); f.mineReads != reads {
		t.Errorf("own requests read again after 15 s")
	}
	now = now.Add(31 * time.Second)
	if nextItem(t, s); f.mineReads != reads+1 {
		t.Errorf("own requests read %d times, before %d", f.mineReads, reads)
	}
	// A new request shows at once.
	call(t, s, "POST", "/api/request", `{"media_type":"movie","tmdb_id":77,"title":"Film"}`)
	if nextItem(t, s); f.mineReads != reads+2 {
		t.Errorf("not read again after a request")
	}

	// Through Silo the episodes of a special are not shown.
	s, f = requestServer(t, nil)
	f.media, f.mapping, f.library, f.episodes = specialMedia, specialMapping, specialLibrary, specialEpList
	later := s.now()
	s.now = func() time.Time { return later }
	nextItem(t, s)
	reads = f.reads
	later = later.Add(61 * time.Second)
	if nextItem(t, s); f.reads != reads {
		t.Errorf("read every minute through Silo too")
	}
}

// "Already monitored" means the card was behind: it must catch up.
func TestCardFollowsARefusal(t *testing.T) {
	s, f := requestServer(t, addOn)
	f.library = meraLibrary
	if it, _ := nextItem(t, s); it.Requested != "" {
		t.Fatalf("%+v", it)
	}
	f.mu.Lock()
	f.library = strings.Replace(meraLibrary, `1,"monitored":false`, `1,"monitored":true`, 1)
	f.mu.Unlock()
	if code, _ := call(t, s, "POST", "/api/series", meraDirect); code != http.StatusConflict {
		t.Fatal(code)
	}
	if it, _ := nextItem(t, s); it.Requested != "in_sonarr" {
		t.Errorf("%+v", it)
	}
}
