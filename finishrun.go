package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Maomao63/silo-plugin-anime-season-manager/anilist"
	"github.com/Maomao63/silo-plugin-anime-season-manager/mapping"
	"github.com/Maomao63/silo-plugin-anime-season-manager/silo"
	"github.com/Maomao63/silo-plugin-anime-season-manager/sonarr"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtimehost"
)

// finishStateKey is the host instance-state key of the plugin's notebook.
const finishStateKey = "finish"

const finishDescription = "Filled by the Anime Season Manager plugin: anime of this season with every episode available."

var errFinishDisabled = errors.New("the Finish module is switched off")

var errFinishBusy = errors.New("a check is already running")

// stateStore is the part of the runtime host that keeps the notebook.
type stateStore interface {
	ReadInstanceState(ctx context.Context, key string) ([]byte, bool, error)
	WriteInstanceState(ctx context.Context, key string, value []byte) error
}

// finishEntry remembers a title the plugin put into a Finish collection.
type finishEntry struct {
	Collection string `json:"collection"` // collection ID
	ItemID     string `json:"item_id"`    // Silo catalog ID
	Total      int    `json:"total"`      // Sonarr episode count when added
	// Removed: the user took the title out themselves; it stays out until
	// Sonarr's episode count changes.
	Removed bool `json:"removed,omitempty"`
	// Pending: written before the add; an add cut off halfway is adopted
	// (title in the collection) or retried (title missing) next run.
	Pending bool `json:"pending,omitempty"`
}

// finishState is the plugin's notebook: only what it added itself.
type finishState struct {
	Collections map[string]string    `json:"collections"` // name -> ID
	Entries     map[int]*finishEntry `json:"entries"`     // AniList ID
	// Deleted: Finish collections the user deleted; never created again.
	Deleted map[string]bool `json:"deleted,omitempty"`
}

// RunSummary is the result of one Finish run.
type RunSummary struct {
	Checked int      `json:"checked"`
	Added   int      `json:"added"`
	Removed int      `json:"removed"`
	Skipped int      `json:"skipped"`
	Notes   []string `json:"notes,omitempty"`
}

// finishConfig is the "finish" settings entry.
type finishConfig struct {
	enabled bool
	sonarr  *sonarr.Client
	profile string
}

func (s *server) finishSettings() finishConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.finish
}

// scheduledTask runs the Finish check on the host's schedule.
type scheduledTask struct {
	pluginv1.UnimplementedScheduledTaskServer
	s *server
}

func (t scheduledTask) Run(ctx context.Context, req *pluginv1.RunScheduledTaskRequest) (*pluginv1.RunScheduledTaskResponse, error) {
	if strings.HasSuffix(req.GetTaskKey(), queueTask) {
		t.s.checkQueue(ctx)
		return &pluginv1.RunScheduledTaskResponse{}, nil
	}
	if !t.s.finishSettings().enabled {
		return &pluginv1.RunScheduledTaskResponse{}, nil
	}
	if _, err := t.s.runFinish(ctx); errors.Is(err, errFinishBusy) {
		slog.Info("anime-season: finish: skipped, a run is already busy")
	} else if err != nil {
		slog.Warn("anime-season: finish: run failed", "error", err)
		return nil, err
	}
	return &pluginv1.RunScheduledTaskResponse{}, nil
}

func (s *server) loadFinishState(ctx context.Context, st stateStore) (*finishState, error) {
	state := &finishState{Collections: map[string]string{}, Entries: map[int]*finishEntry{}}
	raw, found, err := st.ReadInstanceState(ctx, finishStateKey)
	if err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	if found && len(raw) > 0 {
		if err := json.Unmarshal(raw, state); err != nil {
			slog.Warn("anime-season: finish: unreadable state, starting fresh", "error", err)
			state = &finishState{}
		}
	}
	if state.Collections == nil {
		state.Collections = map[string]string{}
	}
	if state.Entries == nil {
		state.Entries = map[int]*finishEntry{}
	}
	if state.Deleted == nil {
		state.Deleted = map[string]bool{}
	}
	return state, nil
}

// finishProfileID picks the configured profile (name or ID) of the key's
// account, else its first profile.
func (s *server) finishProfileID(ctx context.Context, c *silo.Client, want string) (string, error) {
	profiles, err := c.Profiles(ctx)
	if err != nil {
		return "", fmt.Errorf("silo profiles: %w", err)
	}
	if len(profiles) == 0 {
		return "", errors.New("silo: the key's account has no profile")
	}
	if want == "" {
		return profiles[0].ID, nil
	}
	for _, p := range profiles {
		if p.ID == want || strings.EqualFold(p.Name, want) {
			return p.ID, nil
		}
	}
	return "", fmt.Errorf("profile %q not found on the key's account", want)
}

// finishCandidates returns the anime to check: series of the current and
// the previous season that are running or ended in the current season,
// plus every title the notebook holds.
func (s *server) finishCandidates(ctx context.Context, cur anilist.Season, tracked map[int]*finishEntry) (map[int]anilist.Media, error) {
	prev := prevSeason(cur)
	out := map[int]anilist.Media{}
	for _, season := range []anilist.Season{prev, cur} {
		list, err := s.anilist.Season(ctx, season)
		if err != nil {
			return nil, fmt.Errorf("anilist %s: %w", season.Label(), err)
		}
		for _, m := range list {
			if !seriesFormats[m.Format] {
				continue
			}
			end, hasEnd := m.EndSeason()
			// Ended this season, or last season (its last files may have
			// arrived after the season changed).
			finishedNow := m.Status == "FINISHED" && (!hasEnd || end == cur || end == prev)
			if m.Status == "RELEASING" || finishedNow || tracked[m.ID] != nil {
				out[m.ID] = m
			}
		}
	}
	var missing []int
	for id := range tracked {
		if _, ok := out[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		sort.Ints(missing)
		media, err := s.anilist.Media(ctx, missing)
		if err != nil {
			return nil, fmt.Errorf("anilist titles: %w", err)
		}
		for _, m := range media {
			out[m.ID] = m
		}
	}
	return out, nil
}

// pageSeasons are the seasons of the page as it shows them: the last one, the
// current one and the next.
func pageSeasons(now time.Time) (keys []string, seasons []anilist.Season) {
	cur := anilist.SeasonOf(now)
	return []string{"last", "current", "next"}, []anilist.Season{prevSeason(cur), cur, cur.Next()}
}

// prevSeason returns the season before s.
func prevSeason(s anilist.Season) anilist.Season {
	return anilist.SeasonOf(time.Date(s.Year, time.Month(seasonFirstMonth(s.Name)), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -3, 0))
}

// seasonBefore reports whether a lies before b.
func seasonBefore(a, b anilist.Season) bool {
	return a.Year*12+seasonFirstMonth(a.Name) < b.Year*12+seasonFirstMonth(b.Name)
}

func seasonFirstMonth(name string) int {
	switch name {
	case "SPRING":
		return 4
	case "SUMMER":
		return 7
	case "FALL":
		return 10
	}
	return 1
}

// withPrequels adds the prequel chains of the candidates (up to six steps).
func (s *server) withPrequels(ctx context.Context, candidates map[int]anilist.Media) (map[int]anilist.Media, error) {
	all := make(map[int]anilist.Media, len(candidates))
	for id, m := range candidates {
		all[id] = m
	}
	frontier := candidates
	for depth := 0; depth < 6 && len(frontier) > 0; depth++ {
		var need []int
		seen := map[int]bool{}
		for _, m := range frontier {
			for _, p := range m.Prequels() {
				if _, ok := all[p]; !ok && !seen[p] {
					seen[p] = true
					need = append(need, p)
				}
			}
		}
		if len(need) == 0 {
			break
		}
		sort.Ints(need)
		media, err := s.anilist.Media(ctx, need)
		if err != nil {
			return nil, fmt.Errorf("anilist prequels: %w", err)
		}
		frontier = map[int]anilist.Media{}
		for _, m := range media {
			all[m.ID] = m
			frontier[m.ID] = m
		}
	}
	return all, nil
}

// tmdbSeries finds the TMDB series of an anime, directly or via a prequel.
func tmdbSeries(m anilist.Media, entries map[int]mapping.Entry) int {
	if e, ok := entries[m.ID]; ok && e.TMDBTV > 0 {
		return e.TMDBTV
	}
	for _, p := range m.Prequels() {
		if e, ok := entries[p]; ok && e.TMDBTV > 0 {
			return e.TMDBTV
		}
	}
	return 0
}

// finishRun holds the Silo side of one run.
type finishRun struct {
	c       *silo.Client
	profile string
	state   *finishState
	items   map[string]map[string]bool // collection ID -> catalog IDs
	german  bool                       // see germanNames
}

// collectionItems loads a collection's items once per run; ok is false when
// the collection is gone.
func (r *finishRun) collectionItems(ctx context.Context, id string) (map[string]bool, bool, error) {
	if items, ok := r.items[id]; ok {
		return items, true, nil
	}
	items, err := r.c.CollectionItemIDs(ctx, r.profile, id)
	if errors.Is(err, silo.ErrCollectionGone) {
		r.forget(id)
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	r.items[id] = items
	return items, true, nil
}

// forget drops a collection the user deleted and the notebook entries that
// point to it, and remembers its name so it is not created again.
func (r *finishRun) forget(id string) {
	for name, cid := range r.state.Collections {
		if cid == id {
			delete(r.state.Collections, name)
			r.state.Deleted[name] = true
		}
	}
	for aid, e := range r.state.Entries {
		if e.Collection == id {
			delete(r.state.Entries, aid)
		}
	}
}

// finishName is the Finish collection an anime belongs in.
func (r *finishRun) finishName(m anilist.Media, cur anilist.Season) string {
	end, ok := m.EndSeason()
	if !ok {
		end = cur
	}
	if r.german {
		return end.GermanLabel() + "-Finish"
	}
	return end.Label() + "-Finish"
}

// germanNames reports whether the notebook holds collections from before
// 0.8.0, which had German names. They keep them, or every title would move to
// a new collection.
func (s *finishState) germanNames() bool {
	german := func(name string) bool {
		return strings.HasPrefix(name, "Frühling ") || strings.HasPrefix(name, "Sommer ") || strings.HasPrefix(name, "Herbst ")
	}
	for name := range s.Collections {
		if german(name) {
			return true
		}
	}
	for name := range s.Deleted {
		if german(name) {
			return true
		}
	}
	return false
}

// misplaced reports whether a managed title sits in another Finish
// collection than the one it belongs in now (and that one was not deleted).
func (r *finishRun) misplaced(m anilist.Media, e *finishEntry, cur anilist.Season) bool {
	want := r.finishName(m, cur)
	return r.state.Collections[want] != e.Collection && !r.state.Deleted[want]
}

// errCollectionDeleted: the user deleted this Finish collection.
var errCollectionDeleted = errors.New("Finish collection was deleted")

// collectionFor returns the Finish collection of that name, creating it
// unless the user deleted it before.
func (r *finishRun) collectionFor(ctx context.Context, name string) (string, error) {
	if id, ok := r.state.Collections[name]; ok {
		if _, alive, err := r.collectionItems(ctx, id); err != nil {
			return "", err
		} else if alive {
			return id, nil
		}
	}
	if r.state.Deleted[name] {
		return "", errCollectionDeleted
	}
	col, err := r.c.CreateCollection(ctx, r.profile, name, finishDescription)
	if err != nil {
		return "", fmt.Errorf("create collection %q: %w", name, err)
	}
	r.state.Collections[name] = col.ID
	r.items[col.ID] = map[string]bool{}
	return col.ID, nil
}

// runFinish checks the season once. Any error reading AniList, the mapping
// list, Sonarr or Silo stops the run before anything changes; a failed
// change stops it, keeping what was done so far.
func (s *server) runFinish(ctx context.Context) (RunSummary, error) {
	if !s.finishMu.TryLock() {
		return RunSummary{}, errFinishBusy
	}
	defer s.finishMu.Unlock()

	cfg := s.finishSettings()
	if !cfg.enabled {
		return RunSummary{}, errFinishDisabled
	}
	c := s.client()
	if !c.Configured() {
		return RunSummary{}, errors.New("no Silo API key is set")
	}
	if !cfg.sonarr.Configured() {
		return RunSummary{}, errors.New("the Sonarr address or API key is not set")
	}
	st := s.state()
	host := s.host()
	if st == nil || host == nil {
		return RunSummary{}, errors.New("Silo host not available")
	}
	state, err := s.loadFinishState(ctx, st)
	if err != nil {
		return RunSummary{}, err
	}
	profile, err := s.finishProfileID(ctx, c, cfg.profile)
	if err != nil {
		return RunSummary{}, err
	}

	cur := anilist.SeasonOf(s.now())
	candidates, err := s.finishCandidates(ctx, cur, state.Entries)
	if err != nil {
		return RunSummary{}, err
	}
	all, err := s.withPrequels(ctx, candidates)
	if err != nil {
		return RunSummary{}, err
	}
	entries, err := s.mapping.Entries(ctx)
	if err != nil {
		return RunSummary{}, fmt.Errorf("mapping: %w", err)
	}
	series, err := cfg.sonarr.Series(ctx)
	if err != nil {
		return RunSummary{}, err
	}
	if len(series) == 0 {
		// A wrong instance or an empty database would otherwise take every
		// title out again.
		return RunSummary{}, errors.New("Sonarr reports no series (wrong address?)")
	}
	cols, err := c.Collections(ctx, profile)
	if err != nil {
		return RunSummary{}, fmt.Errorf("silo collections: %w", err)
	}
	alive := map[string]bool{}
	for _, col := range cols {
		alive[col.ID] = true
	}
	run := &finishRun{c: c, profile: profile, state: state, items: map[string]map[string]bool{}, german: state.germanNames()}
	for _, id := range state.Collections {
		if !alive[id] {
			run.forget(id)
		}
	}

	// Silo catalog IDs of the TMDB series, in one batch.
	// Silo answers at most 100 IDs per call.
	var tmdbIDs []string
	seenTMDB := map[string]bool{}
	for _, m := range candidates {
		if t := tmdbSeries(m, entries); t > 0 && !seenTMDB[strconv.Itoa(t)] {
			seenTMDB[strconv.Itoa(t)] = true
			tmdbIDs = append(tmdbIDs, strconv.Itoa(t))
		}
	}
	sort.Strings(tmdbIDs)
	presence := map[string]runtimehost.MediaPresence{}
	for start := 0; start < len(tmdbIDs); start += 100 {
		found, err := host.CheckMediaPresence(ctx, "tmdb", "tv", tmdbIDs[start:min(start+100, len(tmdbIDs))])
		if err != nil {
			return RunSummary{}, fmt.Errorf("silo catalog: %w", err)
		}
		for id, p := range found {
			presence[id] = p
		}
	}

	ids := make([]int, 0, len(candidates))
	for id := range candidates {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	var sum RunSummary
	// The notebook is written even when the run's context has ended, so a
	// cut-off run does not forget the collections and titles it created.
	save := func() error {
		raw, err := json.Marshal(state)
		if err != nil {
			return err
		}
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		return st.WriteInstanceState(sctx, finishStateKey, raw)
	}
	prev := prevSeason(cur)
	for _, id := range ids {
		m := candidates[id]
		if e := state.Entries[id]; e != nil {
			if end, ok := m.EndSeason(); ok && seasonBefore(end, prev) {
				// Older than last season: keep it in its collection but stop
				// managing it, so a later sequel or extra episode in Sonarr
				// does not take a finished season out again.
				delete(state.Entries, id)
				continue
			}
		}
		v := evaluate(m, all, entries, series)
		if v.Reason == "no TVDB mapping" || v.Reason == "not in Sonarr" {
			if state.Entries[id] == nil {
				continue // not one of the user's anime
			}
		}
		sum.Checked++
		if err := s.finishOne(ctx, run, m, v, presence, entries, cur, &sum); err != nil {
			if serr := save(); serr != nil {
				slog.Warn("anime-season: finish: save state", "error", serr)
			}
			return sum, err
		}
	}
	if err := save(); err != nil {
		return sum, fmt.Errorf("save state: %w", err)
	}
	slog.Info("anime-season: finish: run done", "checked", sum.Checked, "added", sum.Added,
		"removed", sum.Removed, "skipped", sum.Skipped, "notes", strings.Join(sum.Notes, "; "))
	return sum, nil
}

// finishOne applies the verdict for one anime.
func (s *server) finishOne(ctx context.Context, run *finishRun, m anilist.Media, v Verdict,
	presence map[string]runtimehost.MediaPresence, entries map[int]mapping.Entry, cur anilist.Season, sum *RunSummary) error {
	title := m.DisplayTitle()
	entry := run.state.Entries[m.ID]
	if entry != nil {
		items, alive, err := run.collectionItems(ctx, entry.Collection)
		if err != nil {
			return err
		}
		if alive && entry.Pending {
			if !items[entry.ItemID] {
				delete(run.state.Entries, m.ID) // the add never arrived: retry
				entry = nil
			} else {
				entry.Pending = false
			}
		}
		if entry == nil {
			// fall through to the add below
		} else if !alive {
			entry = nil // collection deleted; forget() dropped the entry
		} else if v.Complete {
			switch {
			case items[entry.ItemID] && run.misplaced(m, entry, cur):
				// The end season changed (e.g. AniList corrected the end
				// date): move it to the right Finish collection.
				err := run.c.RemoveCollectionItem(ctx, run.profile, entry.Collection, entry.ItemID)
				if err != nil && !errors.Is(err, silo.ErrCollectionGone) {
					return fmt.Errorf("move %s: %w", title, err)
				}
				delete(items, entry.ItemID)
				delete(run.state.Entries, m.ID)
				sum.Notes = append(sum.Notes, title+": moved")
				entry = nil
			case items[entry.ItemID]:
				entry.Total, entry.Removed = v.Total, false
				return nil
			case entry.Total == v.Total:
				if !entry.Removed {
					entry.Removed = true
					sum.Notes = append(sum.Notes, title+": taken out by hand, stays out")
				}
				return nil
			}
			// Episode count changed since the user took it out: add again.
			delete(run.state.Entries, m.ID)
			entry = nil
		} else {
			if entry.Removed {
				// The user took it out: remember that through a temporary
				// gap (e.g. a file being replaced).
				return nil
			}
			if items[entry.ItemID] {
				err := run.c.RemoveCollectionItem(ctx, run.profile, entry.Collection, entry.ItemID)
				if err != nil && !errors.Is(err, silo.ErrCollectionGone) {
					return fmt.Errorf("remove %s: %w", title, err)
				}
				delete(items, entry.ItemID)
				sum.Removed++
				sum.Notes = append(sum.Notes, title+": removed ("+v.Reason+")")
			}
			delete(run.state.Entries, m.ID)
			return nil
		}
	}
	if !v.Complete {
		return nil
	}
	tmdb := tmdbSeries(m, entries)
	p, ok := presence[strconv.Itoa(tmdb)]
	if tmdb == 0 || !ok || p.MediaID == "" {
		sum.Skipped++
		sum.Notes = append(sum.Notes, title+": complete, but not in Silo's catalog")
		return nil
	}
	name := run.finishName(m, cur)
	colID, err := run.collectionFor(ctx, name)
	if errors.Is(err, errCollectionDeleted) {
		return nil // the user is done with that season
	}
	if err != nil {
		return err
	}
	items, _, err := run.collectionItems(ctx, colID)
	if err != nil {
		return err
	}
	if items[p.MediaID] {
		return nil // already there (the user put it in): not ours to manage
	}
	added := &finishEntry{Collection: colID, ItemID: p.MediaID, Total: v.Total, Pending: true}
	run.state.Entries[m.ID] = added
	if err := run.c.AddCollectionItem(ctx, run.profile, colID, p.MediaID); err != nil {
		return fmt.Errorf("add %s: %w", title, err)
	}
	added.Pending = false
	items[p.MediaID] = true
	sum.Added++
	sum.Notes = append(sum.Notes, title+": added to "+name)
	return nil
}
