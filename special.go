package main

import "github.com/Maomao63/silo-plugin-anime-season-manager/sonarr"

// TheTVDB, and so Sonarr, keeps every special of a series in season 0. A
// special is therefore not a season but some episodes of that one, and season 0
// as a whole says nothing about it.

// specialState is what Sonarr says about the episodes of a special.
type specialState struct {
	from    int  // its first episode in season 0; 0: not found
	files   int  // its episodes with a file
	missing int  // its listed episodes without one
	wanted  bool // some are missing, and all of those are monitored
}

// special: the title is matched to the series whose special it is, and not to
// another one picked by hand.
func (it *Item) special() bool { return it.specialID > 0 && it.specialID == it.tvdbID }

// specialEpisodes finds the episodes of a special: they start where the mapping
// list says or else on the title's start day. The list often names no place, so
// without one the day alone counts.
func specialEpisodes(it *Item, episodes []sonarr.Episode) specialState {
	byNumber := map[int]sonarr.Episode{}
	byDay, nearest := 0, sameStartDays+1
	for _, e := range episodes {
		if e.Season != 0 || e.Number <= 0 {
			continue
		}
		byNumber[e.Number] = e
		if d, ok := daysApart(it.Start, e.AirDate); ok && (d < nearest || d == nearest && e.Number < byDay) {
			byDay, nearest = e.Number, d
		}
	}
	from := byDay
	if listed, ok := byNumber[it.specialOffset+1]; ok && it.specialOffset > 0 {
		if d, dated := daysApart(it.Start, listed.AirDate); byDay == 0 || !dated || d <= sameStartDays {
			from = listed.Number
		}
	}
	if from == 0 {
		return specialState{}
	}
	st := specialState{from: from}
	off := 0
	for n := from; n < from+max(it.Episodes, 1); n++ {
		e, ok := byNumber[n]
		switch {
		case !ok: // not listed yet
		case e.HasFile:
			st.files++
		default:
			st.missing++
			if !e.Monitored {
				off++
			}
		}
	}
	st.wanted = st.missing > 0 && off == 0
	return st
}

// applySpecial shows the state of a special's own episodes.
func applySpecial(it *Item, sr sonarr.Series, proof sonarrProof, asked bool) {
	if !asked && it.sonarrID > 0 {
		it.Lookup = "searching"
		return
	}
	st := proof.special
	if st.from > 0 && it.Episodes > 0 {
		it.Files, it.Total = st.files, it.Episodes
	}
	switch {
	case it.Total > 0 && it.Files >= it.Total:
		it.Requested = "available"
	case sr.Monitored && st.wanted, it.Total == 0 && st.files > 0 && st.missing == 0:
		it.Requested = "in_sonarr"
	default:
		it.Lookup = "special"
	}
}
