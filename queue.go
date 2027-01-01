package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Maomao63/silo-plugin-anime-season-manager/mapping"
	"github.com/Maomao63/silo-plugin-anime-season-manager/sonarr"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/httproute"
)

// The queue holds titles somebody wants although TheTVDB does not list them
// yet. Every hour the plugin looks again, and requests in Sonarr what is listed
// by then and certain. What is not certain stays, with a note, for the user.

const (
	queueTask     = "queue" // the scheduled task's ID in manifest.json
	queueStateKey = "queue"
	queueEvery    = time.Hour
	queueLimit    = 200
	queueKept     = 10 // requested titles the page still names
	queueKeptFor  = 14 * 24 * time.Hour
	queueBudget   = 5 * time.Minute
)

// States of a queued title.
const (
	queueWaiting = "waiting" // not listed yet
	queueUnsure  = "unsure"  // listed, but which season it is is not certain
	queueSpecial = "special" // listed under the specials, which are not requested
	queueFailed  = "failed"  // Sonarr refused or did not answer; tried again
)

type queueEntry struct {
	AniListID int       `json:"anilist_id"`
	TVDBID    int       `json:"tvdb_id,omitempty"` // the series, if picked by hand
	Not       []int     `json:"not,omitempty"`     // series the user has turned down for it
	Title     string    `json:"title"`
	Cover     string    `json:"cover,omitempty"`
	Start     string    `json:"start,omitempty"`
	By        string    `json:"by,omitempty"` // profile name
	Added     time.Time `json:"added"`
	Checked   time.Time `json:"checked,omitzero"`
	State     string    `json:"state"`
	Note      string    `json:"note,omitempty"`   // translated by the page
	Detail    string    `json:"detail,omitempty"` // another program's own words
}

type queueDone struct {
	AniListID int       `json:"anilist_id"`
	Title     string    `json:"title"`
	Cover     string    `json:"cover,omitempty"`
	Done      time.Time `json:"done"`
}

type queueFile struct {
	Entries []queueEntry `json:"entries"`
	Done    []queueDone  `json:"done,omitempty"`
}

type queueView struct {
	Entries []queueEntry `json:"entries"`
	Done    []queueDone  `json:"done"`
}

func (q queueFile) view() *queueView {
	v := &queueView{Entries: q.Entries, Done: q.Done}
	if v.Entries == nil {
		v.Entries = []queueEntry{}
	}
	if v.Done == nil {
		v.Done = []queueDone{}
	}
	return v
}

func (q queueFile) find(aniListID int) int {
	return slices.IndexFunc(q.Entries, func(e queueEntry) bool { return e.AniListID == aniListID })
}

func (q *queueFile) remove(aniListID int) {
	q.Entries = slices.DeleteFunc(q.Entries, func(e queueEntry) bool { return e.AniListID == aniListID })
}

// queueRunner guards the queue. The zero value is ready.
type queueRunner struct {
	file sync.Mutex // held for a read and the write that follows
	run  sync.Mutex // held while titles are checked
	mu   sync.Mutex
	last time.Time // start of the last check in this process
}

// readQueue reads the queue as it is stored. An unreadable one is an error and
// never replaced by an empty one.
func (s *server) readQueue(ctx context.Context) (queueFile, error) {
	var q queueFile
	st := s.state()
	if st == nil {
		return q, errors.New("no state store")
	}
	raw, found, err := st.ReadInstanceState(ctx, queueStateKey)
	if err != nil || !found || len(raw) == 0 {
		return q, err
	}
	if err := json.Unmarshal(raw, &q); err != nil {
		return queueFile{}, fmt.Errorf("unreadable queue: %w", err)
	}
	return q, nil
}

// changeQueue applies one change to the stored queue.
func (s *server) changeQueue(ctx context.Context, change func(*queueFile)) error {
	s.queue.file.Lock()
	defer s.queue.file.Unlock()
	q, err := s.readQueue(ctx)
	if err != nil {
		return err
	}
	change(&q)
	raw, err := json.Marshal(q)
	if err != nil {
		return err
	}
	return s.state().WriteInstanceState(ctx, queueStateKey, raw)
}

// applyQueue marks the queued titles nothing better is known about.
func applyQueue(items []*Item, q queueFile) {
	for _, it := range items {
		if i := q.find(it.AniListID); i >= 0 && it.Requested == "" {
			it.Queue = q.Entries[i].State
		}
	}
}

// ---------- checking ----------

// queueIfDue starts a check when the scheduled one seems not to run.
func (s *server) queueIfDue(ctx context.Context, q queueFile) {
	now := s.now()
	due := slices.ContainsFunc(q.Entries, func(e queueEntry) bool {
		return now.Sub(e.Added) > queueEvery && now.Sub(e.Checked) > queueEvery+10*time.Minute
	})
	s.queue.mu.Lock()
	due = due && now.Sub(s.queue.last) > queueEvery
	if due {
		s.queue.last = now
	}
	s.queue.mu.Unlock()
	if due {
		go func() {
			bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), queueBudget)
			defer cancel()
			s.checkQueue(bg)
		}()
	}
}

// settleQueued takes a title out that the user has just settled by hand: by
// saying which season it is, or by picking one of an unsure title. One that
// waits stays, as the user may have wanted an earlier season as well.
func (s *server) settleQueued(ctx context.Context, body seriesRequest) {
	q, err := s.readQueue(ctx)
	if i := q.find(body.AniListID); err != nil || i < 0 || !body.Link && q.Entries[i].State != queueUnsure && q.Entries[i].State != queueSpecial {
		return
	}
	if err := s.changeQueue(ctx, func(q *queueFile) { q.remove(body.AniListID) }); err != nil {
		slog.Warn("anime-season: queue", "error", err)
	}
}

// checkQueue looks at every queued title, one after the other. With ids, only
// at those. It does nothing and returns false while another check is going on.
func (s *server) checkQueue(ctx context.Context, ids ...int) bool {
	if _, _, on := s.directMode(); !on {
		return true
	}
	if !s.queue.run.TryLock() {
		return false
	}
	defer s.queue.run.Unlock()
	q, err := s.readQueue(ctx)
	if err != nil {
		slog.Warn("anime-season: queue", "error", err)
		return true
	}
	if len(ids) == 0 {
		s.queue.mu.Lock()
		s.queue.last = s.now()
		s.queue.mu.Unlock()
	}
	var library map[int]sonarr.Series // read once for all
	for _, listed := range q.Entries {
		if ctx.Err() != nil {
			return true
		}
		if len(ids) > 0 && !slices.Contains(ids, listed.AniListID) {
			continue
		}
		// It may have been taken out or changed while the others were checked.
		now, err := s.readQueue(ctx)
		at := now.find(listed.AniListID)
		if err != nil || at < 0 {
			continue
		}
		e := now.Entries[at]
		got := s.checkQueued(ctx, e, &library)
		if ctx.Err() != nil && !got.done {
			return true // cut short, which says nothing about the title
		}
		err = s.changeQueue(context.WithoutCancel(ctx), func(q *queueFile) {
			i := q.find(e.AniListID)
			if got.done {
				q.remove(e.AniListID)
				q.Done = append([]queueDone{{AniListID: e.AniListID, Title: e.Title, Cover: e.Cover, Done: s.now()}}, q.Done...)
			} else if i >= 0 {
				q.Entries[i].State, q.Entries[i].Note, q.Entries[i].Detail = got.state, got.note, got.detail
				if got.state != queueFailed {
					q.Entries[i].Checked = s.now()
				}
			}
			q.Done = slices.DeleteFunc(q.Done, func(d queueDone) bool { return s.now().Sub(d.Done) > queueKeptFor })
			q.Done = q.Done[:min(len(q.Done), queueKept)]
		})
		if err != nil {
			slog.Warn("anime-season: queue", "error", err)
		}
		if got.done {
			s.res.forgetMisses(e.AniListID)
			slog.Info("anime-season: queue: in sonarr now", "title", e.Title, "anilist_id", e.AniListID)
		}
	}
	return true
}

// forgetMisses drops what searches in vain said about a title.
func (r *resolver) forgetMisses(aniListID int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.misses {
		if strings.HasSuffix(key, missKey("", aniListID)) {
			delete(r.misses, key)
		}
	}
}

type queueResult struct {
	done                bool
	state, note, detail string
}

// checkQueued looks for one title on TheTVDB and requests it when its series
// and season are certain.
func (s *server) checkQueued(ctx context.Context, e queueEntry, known *map[int]sonarr.Series) queueResult {
	away := queueResult{state: queueFailed, note: "Sonarr cannot be reached right now. The plugin tries again by itself."}
	cfg, sc, on := s.directMode()
	if !on {
		return away
	}
	it, err := s.queuedItem(ctx, e.AniListID)
	if err != nil || it == nil {
		return queueResult{state: queueFailed, note: "AniList cannot be reached right now."}
	}
	if *known == nil {
		if *known, err = sc.Series(ctx); err != nil {
			return away
		}
	}
	library := *known
	sr, ok := library[e.TVDBID]
	switch {
	case e.TVDBID > 0 && !ok:
		sr, err = sc.LookupID(ctx, e.TVDBID)
		ok = err == nil
		if errors.Is(err, sonarr.ErrUnknown) {
			err = nil
		}
	case e.TVDBID == 0:
		sr, ok, err = s.findSeries(ctx, sc, it, library)
	}
	if err != nil {
		slog.Warn("anime-season: queue", "title", it.Title, "error", err)
		return queueResult{state: queueFailed, note: "Sonarr's search does not answer right now. The plugin tries again by itself."}
	}
	waiting := queueResult{state: queueWaiting}
	unsure := queueResult{state: queueUnsure, note: "TheTVDB lists the series, but it is not certain which season this title is. Please pick it yourself."}
	if !ok || slices.Contains(e.Not, sr.TVDBID) {
		return waiting
	}
	have, in := library[sr.TVDBID]
	if !in {
		sr.ID = 0
	}
	if it.specialID == sr.TVDBID {
		return queueResult{state: queueSpecial, note: "TheTVDB lists this title under the specials of its series, which the plugin does not request."}
	}
	season, guessed := s.seasonOf(ctx, sc, it, sr)
	if season == 0 {
		switch {
		case in && takesUnknown(it, have):
			return queueResult{done: true} // Sonarr takes it by itself
		case ownSeason(it, sr) > 0 || it.sequel || len(sr.Seasons) == 0:
			return waiting // its season is still to come
		}
		return unsure
	}
	if sn, ok := have.Season(season); in && ok && have.Monitored && sn.Monitored {
		return queueResult{done: true}
	}
	if guessed {
		// Only counted on from the prequel: nobody looks at it before it is
		// requested, so the episodes must say so too.
		if !in {
			return unsure
		}
		episodes, err := sc.Episodes(ctx, sr.ID)
		if err != nil {
			return away
		}
		if !guessProven(it, season, episodes) {
			return unsure
		}
	}
	_, err = s.requestFor(ctx, sc, cfg, it, seriesRequest{AniListID: it.AniListID, TVDBID: sr.TVDBID, Seasons: []int{season}})
	var no *refusal
	if errors.As(err, &no) {
		slog.Warn("anime-season: queue: not requested", "title", it.Title, "tvdb_id", sr.TVDBID, "reason", no)
		return queueResult{state: queueFailed, note: no.message, detail: no.detail}
	}
	if err != nil {
		return away
	}
	*known = nil // changed
	return queueResult{done: true}
}

// guessProven: the season begins within a month of the title's start, of which
// AniList may know only the month.
func guessProven(it *Item, season int, episodes []sonarr.Episode) bool {
	first := ""
	for _, e := range episodes {
		if e.Season == season && e.AirDate != "" && (first == "" || e.AirDate < first) {
			first = e.AirDate
		}
	}
	start := it.Start
	if len(start) == len("2027-04") {
		start += "-15"
	}
	d, ok := daysApart(start, first)
	return seriesFormats[it.Format] && ok && d <= 31
}

// queuedItem is the anime with everything known about it, also when its season
// has left the page. nil: AniList no longer has it.
func (s *server) queuedItem(ctx context.Context, aniListID int) (*Item, error) {
	if it := s.seasonItem(ctx, aniListID); it != nil {
		return it, nil
	}
	media, err := s.anilist.Media(ctx, []int{aniListID})
	if err != nil || len(media) == 0 {
		return nil, err
	}
	entries, err := s.mapping.Entries(ctx)
	if err != nil {
		entries = map[int]mapping.Entry{}
	}
	it := buildItem(media[0], entries)
	s.loadMatches(ctx)
	s.applyMatches([]*Item{&it}, s.arrLists(ctx))
	return &it, nil
}

// ---------- route ----------

type queueRequest struct {
	Action    string `json:"action"` // add, remove or check
	AniListID int    `json:"anilist_id"`
	TVDBID    int    `json:"tvdb_id"` // with add: the series, if picked by hand
	Not       []int  `json:"not"`     // with add: series that are not it
}

func (s *server) handleQueue(ctx context.Context, viewer httproute.Viewer, req *pluginv1.HandleHTTPRequest) (*pluginv1.HandleHTTPResponse, error) {
	// As for requests: no cross-site form can send this content type.
	if !strings.HasPrefix(strings.ToLower(httproute.Header(req, "Content-Type")), "application/json") {
		return jsonError(http.StatusUnsupportedMediaType, "JSON expected."), nil
	}
	profileID, _, _, no := s.directAccess(ctx, viewer)
	if no != nil {
		return no, nil
	}
	var body queueRequest
	if err := json.Unmarshal(req.GetBody(), &body); err != nil || body.TVDBID < 0 || len(body.Not) > 50 || body.AniListID <= 0 && body.Action != "check" {
		return jsonError(http.StatusBadRequest, "Invalid request."), nil
	}
	notSaved := func(err error) *pluginv1.HandleHTTPResponse {
		slog.Warn("anime-season: queue", "error", err)
		return jsonError(http.StatusBadGateway, "The queue could not be saved. Please try again.")
	}
	switch body.Action {
	case "remove":
		err := s.changeQueue(ctx, func(q *queueFile) {
			q.remove(body.AniListID)
		})
		if err != nil {
			return notSaved(err), nil
		}
		return jsonOK(map[string]string{"state": "removed", "message": "Taken out of the queue:"})
	case "add", "check":
	default:
		return jsonError(http.StatusBadRequest, "Invalid request."), nil
	}
	return s.runRequest(ctx, stateKey(profileID, queueTask, body.AniListID), func(ctx context.Context) *pluginv1.HandleHTTPResponse {
		// A long queue takes longer than a request may.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), queueBudget)
		defer cancel()
		if body.Action == "add" {
			if no := s.addToQueue(ctx, viewer.ProfileName, body); no != nil {
				return no
			}
		}
		// A look right away: TheTVDB may list it by now.
		var ids []int
		if body.AniListID > 0 {
			ids = []int{body.AniListID}
		}
		ran := s.checkQueue(ctx, ids...)
		if body.Action == "check" && !ran {
			return jsonError(http.StatusConflict, "A check is already running.")
		}
		q, err := s.readQueue(context.WithoutCancel(ctx))
		switch {
		case err != nil:
			slog.Warn("anime-season: queue", "error", err)
			return jsonError(http.StatusBadGateway, "The queue cannot be read right now.")
		case body.AniListID == 0:
			return jsonResponse(http.StatusOK, map[string]string{"state": "checked", "message": "The queue was checked."})
		case q.find(body.AniListID) < 0:
			return jsonResponse(http.StatusOK, map[string]string{"state": "in_sonarr", "message": "TheTVDB lists it by now. It is in Sonarr:"})
		}
		return jsonResponse(http.StatusOK, map[string]string{"state": "queued", "message": "In the queue:"})
	}), nil
}

// addToQueue returns an answer only if the title could not be added.
func (s *server) addToQueue(ctx context.Context, by string, body queueRequest) *pluginv1.HandleHTTPResponse {
	it := s.seasonItem(ctx, body.AniListID)
	if it == nil || !directItem(it) {
		return jsonError(http.StatusNotFound, "This title is no longer on the page. Please reload it.")
	}
	full := false
	err := s.changeQueue(ctx, func(q *queueFile) {
		e := queueEntry{AniListID: it.AniListID, TVDBID: body.TVDBID, Not: body.Not, Title: it.Title, Cover: it.Cover, Start: it.Start,
			By: by, Added: s.now(), State: queueWaiting}
		if i := q.find(it.AniListID); i >= 0 {
			e.Added = q.Entries[i].Added
			q.Entries[i] = e
		} else if full = len(q.Entries) >= queueLimit; !full {
			q.Entries = append(q.Entries, e)
		}
	})
	if err != nil {
		slog.Warn("anime-season: queue", "error", err)
		return jsonError(http.StatusBadGateway, "The queue could not be saved. Please try again.")
	}
	if full {
		return jsonError(http.StatusConflict, "The queue is full.")
	}
	return nil
}
