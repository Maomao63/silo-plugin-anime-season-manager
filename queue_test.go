package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

func runQueueTask(t *testing.T, s *server) {
	t.Helper()
	if _, err := (scheduledTask{s: s}).Run(context.Background(), &pluginv1.RunScheduledTaskRequest{TaskKey: "plugin.7.queue"}); err != nil {
		t.Fatal(err)
	}
}

func TestQueueWaitsForTheTVDB(t *testing.T) {
	s, f := requestServer(t, addOn)
	listed := f.lookup
	f.lookup = `[]`
	code, out := call(t, s, "POST", "/api/queue", `{"action":"add","anilist_id":5}`)
	if code != http.StatusOK || out["state"] != "queued" {
		t.Fatalf("%d %v", code, out)
	}
	page, _, _ := seasonsOf(t, s, "")
	if page.Queue == nil || len(page.Queue.Entries) != 1 || page.Queue.Entries[0].State != queueWaiting || page.Queue.Entries[0].Checked.IsZero() {
		t.Fatalf("%+v", page.Queue)
	}
	if it, _ := nextItem(t, s); it.Queue != queueWaiting || it.Requested != "" {
		t.Errorf("%+v", it)
	}
	runQueueTask(t, s)
	if _, a := f.counts(); a != 0 {
		t.Fatalf("added too early: %v", f.adds)
	}

	f.mu.Lock()
	f.lookup = listed
	f.mu.Unlock()
	runQueueTask(t, s)
	runQueueTask(t, s)
	if c, a := f.counts(); c != 0 || a != 1 {
		t.Fatalf("silo %v, sonarr %v", f.creates, f.adds)
	}
	page, _, _ = seasonsOf(t, s, "")
	if len(page.Queue.Entries) != 0 || len(page.Queue.Done) != 1 || page.Queue.Done[0].AniListID != 5 {
		t.Errorf("%+v", page.Queue)
	}
}

// A title whose season has left the page is still looked after.
func TestQueueOutlivesThePage(t *testing.T) {
	s, f := requestServer(t, addOn)
	listed := f.lookup
	f.lookup = `[]`
	call(t, s, "POST", "/api/queue", `{"action":"add","anilist_id":5}`)
	f.mu.Lock()
	f.lookup, f.byID = listed, true
	f.mu.Unlock()
	now := time.Date(2027, 8, 1, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	runQueueTask(t, s)
	if _, a := f.counts(); a != 1 {
		t.Errorf("%v", f.adds)
	}
}

func TestQueueKeepsWhatFails(t *testing.T) {
	s, f := requestServer(t, addOn)
	f.lookup = "" // Sonarr's search answers 503
	if code, out := call(t, s, "POST", "/api/queue", `{"action":"add","anilist_id":5}`); code != http.StatusOK || out["state"] != "queued" {
		t.Fatalf("%d %v", code, out)
	}
	q, err := s.readQueue(context.Background())
	if err != nil || len(q.Entries) != 1 || q.Entries[0].State != queueFailed || q.Entries[0].Note == "" || !q.Entries[0].Checked.IsZero() {
		t.Fatalf("%v %+v", err, q)
	}
	if code, out := call(t, s, "POST", "/api/queue", `{"action":"remove","anilist_id":5}`); code != http.StatusOK || out["state"] != "removed" {
		t.Errorf("%d %v", code, out)
	}
	if q, _ := s.readQueue(context.Background()); len(q.Entries) != 0 {
		t.Errorf("%+v", q)
	}
}

// A season that is only counted on from the prequel is not requested unseen.
func TestQueueDoesNotGuess(t *testing.T) {
	s, f := requestServer(t, addOn)
	f.media = `{"id":5,"format":"TV","title":{"romaji":"Ganz Neu 2"},"startDate":{"year":2027,"month":1,"day":5},"relations":{"edges":[{"relationType":"PREQUEL","node":{"id":1,"type":"ANIME","format":"TV"}}]}}`
	f.mapping = `[{"anilist_id":1,"tvdb_id":486194,"season":{"tvdb":1}}]`
	f.lookup = strings.Replace(f.lookup, `"seasonNumber":1,"monitored"`, `"seasonNumber":2,"monitored"`, 1)
	call(t, s, "POST", "/api/queue", `{"action":"add","anilist_id":5}`)
	q, _ := s.readQueue(context.Background())
	if _, a := f.counts(); a != 0 || len(q.Entries) != 1 || q.Entries[0].State != queueUnsure {
		t.Errorf("%v %+v", f.adds, q)
	}
}

func TestQueueIsGuarded(t *testing.T) {
	s, _ := requestServer(t, addOn)
	h := viewerHeaders("other")
	h["Content-Type"] = "application/json"
	r, err := s.Handle(context.Background(), &pluginv1.HandleHTTPRequest{Method: "POST", Path: "/api/queue", Headers: h, Body: []byte(`{"action":"add","anilist_id":5}`)})
	if err != nil || r.GetStatusCode() != http.StatusForbidden {
		t.Errorf("%v %d", err, r.GetStatusCode())
	}
	// What cannot be read is not replaced.
	st := s.state().(*memStore)
	_ = st.WriteInstanceState(context.Background(), queueStateKey, []byte("broken"))
	if code, _ := call(t, s, "POST", "/api/queue", `{"action":"add","anilist_id":5}`); code != http.StatusBadGateway {
		t.Errorf("%d", code)
	}
	if raw, _, _ := st.ReadInstanceState(context.Background(), queueStateKey); string(raw) != "broken" {
		t.Errorf("%s", raw)
	}

	s, _ = requestServer(t, nil)
	if code, _ := call(t, s, "POST", "/api/queue", `{"action":"add","anilist_id":5}`); code != http.StatusConflict {
		t.Errorf("without direct mode: %d", code)
	}
}

// The page is told when nothing has changed, and a restart costs no new call
// to AniList.
func TestPageIsCheapToRepeat(t *testing.T) {
	s, f := requestServer(t, addOn)
	first, version, _ := seasonsOf(t, s, "")
	for range 50 { // until nothing is looked up any more
		if !first.Resolving {
			break
		}
		time.Sleep(5 * time.Millisecond)
		first, version, _ = seasonsOf(t, s, "")
	}
	if _, again, unchanged := seasonsOf(t, s, version); !unchanged || again != version {
		t.Errorf("%v %s %s", unchanged, again, version)
	}
	asked := f.seasonReads
	_, seasons := pageSeasons(s.now())
	winter := seasons[2]
	fresh := newServer()
	fresh.now, fresh.state = s.now, s.state
	if media, _, ok := fresh.restoreSeason(winter); !ok || len(media) != 1 {
		t.Fatalf("not kept: %v %v", ok, media)
	}
	s.anilist.Restore = nil
	if _, _, unchanged := seasonsOf(t, s, version); !unchanged || f.seasonReads != asked {
		t.Errorf("asked %d times, then %d", asked, f.seasonReads)
	}
}

// A slow Sonarr does not hold the page up once its list is known.
func TestOldListIsShownAtOnce(t *testing.T) {
	var c arrCache[int]
	now := time.Now()
	at := func() time.Time { return now }
	hold := make(chan struct{})
	list := map[int]int{1: 1}
	load := func(context.Context) (map[int]int, error) { return list, nil }
	if got, updating := c.get(context.Background(), at, "x", load); got[1] != 1 || updating {
		t.Fatal(got, updating)
	}
	now = now.Add(time.Minute)
	slow := func(context.Context) (map[int]int, error) { <-hold; return map[int]int{1: 2}, nil }
	if got, updating := c.get(context.Background(), at, "x", slow); got[1] != 1 || !updating {
		t.Fatal(got, updating)
	}
	// After a change the old list does not count, nor does the read under way.
	c.expire()
	if got, updating := c.get(context.Background(), at, "x", func(context.Context) (map[int]int, error) { return map[int]int{1: 3}, nil }); got[1] != 3 || updating {
		t.Fatal(got, updating)
	}
	close(hold)
	time.Sleep(20 * time.Millisecond)
	if got, _ := c.get(context.Background(), at, "x", load); got[1] != 3 {
		t.Fatal(got)
	}
}

func queued(t *testing.T, s *server) queueFile {
	t.Helper()
	q, err := s.readQueue(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return q
}

// Season 2 is known to be missing: season 1, the only one listed, is not it.
func TestQueueDoesNotTakeAnotherSeason(t *testing.T) {
	s, f := requestServer(t, addOn)
	f.media = `{"id":5,"format":"TV","title":{"romaji":"Ganz Neu"},"startDate":{"year":2027,"month":1,"day":5}}`
	f.mapping = `[{"anilist_id":5,"tvdb_id":486194,"season":{"tvdb":2}}]`
	call(t, s, "POST", "/api/queue", `{"action":"add","anilist_id":5}`)
	if _, a := f.counts(); a != 0 || len(queued(t, s).Entries) != 1 || queued(t, s).Entries[0].State != queueWaiting {
		t.Errorf("%v %+v", f.adds, queued(t, s))
	}
	// Nor is the only season certain when nothing says so.
	s2, f2 := requestServer(t, addOn)
	f2.media = f.media
	call(t, s2, "POST", "/api/queue", `{"action":"add","anilist_id":5,"tvdb_id":486194}`)
	if _, a := f2.counts(); a != 0 || queued(t, s2).Entries[0].State != queueUnsure {
		t.Errorf("%v %+v", f2.adds, queued(t, s2))
	}
}

func TestQueueLeavesATurnedDownSeries(t *testing.T) {
	s, f := requestServer(t, addOn)
	call(t, s, "POST", "/api/queue", `{"action":"add","anilist_id":5,"not":[486194]}`)
	if _, a := f.counts(); a != 0 || len(queued(t, s).Entries) != 1 {
		t.Errorf("%v %+v", f.adds, queued(t, s))
	}
}

func TestQueueNeedsProofForAGuess(t *testing.T) {
	for name, tc := range map[string]struct {
		episodes string
		done     bool
	}{
		"no date":        {`[{"id":1,"seasonNumber":1,"airDate":""}]`, false},
		"same month":     {`[{"id":1,"seasonNumber":1,"airDate":"2027-01-09"}]`, true},
		"another season": {`[{"id":1,"seasonNumber":1,"airDate":"2026-11-01"}]`, false},
		"unreadable":     {`broken`, false},
	} {
		s, f := requestServer(t, addOn)
		f.media = `{"id":5,"format":"TV","title":{"romaji":"Ganz Neu 2"},"startDate":{"year":2027,"month":1},"relations":{"edges":[{"relationType":"PREQUEL","node":{"id":1,"type":"ANIME","format":"TV"}}]}}`
		f.mapping = `[{"anilist_id":1,"tvdb_id":486194,"season":{"tvdb":1}}]`
		// Season 2 is off, season 1 on.
		f.library = strings.NewReplacer(`1,"monitored":false`, `1,"monitored":true`, `2,"monitored":true`, `2,"monitored":false`).Replace(meraLibrary)
		f.episodes = strings.ReplaceAll(tc.episodes, `"seasonNumber":1`, `"seasonNumber":2`)
		call(t, s, "POST", "/api/queue", `{"action":"add","anilist_id":5}`)
		if got := len(queued(t, s).Entries) == 0; got != tc.done || (len(f.updates) > 0) != tc.done {
			t.Errorf("%s: %+v %v", name, queued(t, s), f.updates)
		}
	}
}

// What the user settles by hand leaves the queue; what waits stays.
func TestQueueAndRequestsByHand(t *testing.T) {
	for state, left := range map[string]int{queueUnsure: 0, queueWaiting: 1} {
		s, _ := requestServer(t, addOn)
		err := s.changeQueue(context.Background(), func(q *queueFile) {
			q.Entries = []queueEntry{{AniListID: 5, State: state}}
		})
		if code, _ := call(t, s, "POST", "/api/series", meraDirect); err != nil || code != http.StatusCreated || len(queued(t, s).Entries) != left {
			t.Errorf("%s: %v %d %+v", state, err, code, queued(t, s))
		}
	}
}

// While the long check runs, a title is queued without waiting for it.
func TestQueueDoesNotWaitForACheck(t *testing.T) {
	s, _ := requestServer(t, addOn)
	s.queue.run.Lock()
	defer s.queue.run.Unlock()
	if code, out := call(t, s, "POST", "/api/queue", `{"action":"add","anilist_id":5}`); code != http.StatusOK || out["state"] != "queued" {
		t.Errorf("%d %v", code, out)
	}
	if code, _ := call(t, s, "POST", "/api/queue", `{"action":"check"}`); code != http.StatusConflict {
		t.Errorf("%d", code)
	}
}

// A list thrown away while a page waits for it is read again, not taken for
// an empty one.
func TestResetWhileWaiting(t *testing.T) {
	var c arrCache[int]
	hold, began := make(chan struct{}), make(chan struct{}, 2)
	load := func(context.Context) (map[int]int, error) {
		began <- struct{}{}
		<-hold
		return map[int]int{1: 1}, nil
	}
	got := make(chan map[int]int)
	go func() {
		list, _ := c.get(context.Background(), time.Now, "x", load)
		got <- list
	}()
	<-began
	c.reset()
	close(hold)
	if list := <-got; list[1] != 1 {
		t.Errorf("%v", list)
	}
}
