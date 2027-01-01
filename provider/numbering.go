package provider

import (
	"sort"
	"time"
)

// Upload is one video of a channel or playlist, as its listing reports it.
type Upload struct {
	VideoID   string
	Title     string
	Published time.Time
	// PlaylistPosition is one-based for a playlist and zero for a channel.
	// Keep it across episode orders, even when the listing is sorted by date.
	PlaylistPosition int
}

// NumberedUpload is an upload placed in a season and given an episode number.
type NumberedUpload struct {
	Upload
	Season  int
	Episode int
	// AirDate is the upload's date (YYYY-MM-DD) in the configured time zone.
	// Silo links a dated file ("2024-01-02 - Title [id].mkv") to the episode
	// with that air date, so it must be the same date the downloader put in
	// the file name.
	AirDate string
}

// The two digits after MMDD must not spill into the next day's numbers.
const maxDailyIndex = 99

// SeasonMode chooses how uploads are grouped and numbered.
type SeasonMode string

const (
	// SeasonsByYear makes each year a season, episodes MMDDxx.
	SeasonsByYear SeasonMode = "year"
	// SingleSeason puts every upload in season 1, episodes YYYYMMDDxx: one
	// list instead of a season per year. 2024010201 still fits Silo's 32-bit
	// episode numbers, as does every date up to the year 2147.
	SingleSeason SeasonMode = "single"
	// Pinchflat uses the Media Center preset's year, date and source index.
	Pinchflat SeasonMode = "pinchflat"
)

// ParseSeasonMode reads a configured mode; unknown or empty means by year.
func ParseSeasonMode(value string) SeasonMode {
	switch SeasonMode(value) {
	case SingleSeason, Pinchflat:
		return SeasonMode(value)
	}
	return SeasonsByYear
}

// Number defaults to ZeroQI's Absolute Series Scanner numbering. The year
// is the season and the episode number is MMDDxx, counting up from 01 in
// upload order. The 100th upload takes 00 so the first 99 keep their numbers.
// SingleSeason puts the year before MMDDxx in season 1.
//
// Pinchflat assigns indexes in discovery order. We approximate a fresh
// index from YouTube's current listing (see pinchflatDay).
//
// Uploads without a publish time cannot be placed and are left out. The
// result is sorted by season and episode.
func Number(uploads []Upload, loc *time.Location, mode SeasonMode) []NumberedUpload {
	return numberWithoutFiles(datedUploads(uploads, loc, mode), mode)
}

// datedUploads keeps every candidate until we know which ones have files.
// Episode is the base number of the date, without the daily index.
func datedUploads(uploads []Upload, loc *time.Location, mode SeasonMode) []NumberedUpload {
	if loc == nil {
		loc = time.UTC
	}
	sorted := make([]NumberedUpload, 0, len(uploads))
	seen := make(map[string]struct{}, len(uploads))
	for _, upload := range uploads {
		if upload.Published.IsZero() || upload.VideoID == "" {
			continue
		}
		if _, dup := seen[upload.VideoID]; dup {
			continue
		}
		seen[upload.VideoID] = struct{}{}
		local := upload.Published.In(loc)
		numbered := NumberedUpload{
			Upload:  upload,
			Season:  local.Year(),
			Episode: int(local.Month())*10000 + local.Day()*100,
			AirDate: local.Format(time.DateOnly),
		}
		if mode == SingleSeason {
			numbered.Season = 1
			numbered.Episode += local.Year() * 1000000
		}
		sorted = append(sorted, numbered)
	}
	sort.Slice(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.AirDate != b.AirDate {
			return a.AirDate < b.AirDate
		}
		if mode == Pinchflat && a.PlaylistPosition != b.PlaylistPosition {
			return a.PlaylistPosition < b.PlaylistPosition
		}
		if !a.Published.Equal(b.Published) {
			return a.Published.Before(b.Published)
		}
		return a.VideoID < b.VideoID
	})

	return sorted
}

func numberWithoutFiles(sorted []NumberedUpload, mode SeasonMode) []NumberedUpload {
	out := make([]NumberedUpload, 0, len(sorted))
	for len(sorted) > 0 {
		end := 1
		for end < len(sorted) && sorted[end].AirDate == sorted[0].AirDate {
			end++
		}
		day := sorted[:end]
		sorted = sorted[end:]
		first := 1
		if mode == Pinchflat {
			day, first = pinchflatDay(day)
		} else if len(day) > maxDailyIndex {
			// Emit 00 first to keep the result sorted by episode number.
			out = append(out, day[maxDailyIndex])
			day = day[:maxDailyIndex]
		}
		for i, upload := range day {
			upload.Episode += first + i
			out = append(out, upload)
		}
	}
	return out
}

// pinchflatDay returns the uploads with a two-digit index and the index of
// the first one in episode order. Playlists count up from 00 in list order.
// Channels count down from 99, newest first, so a day with two uploads
// has the earlier video at 98 and the later one at 99.
func pinchflatDay(day []NumberedUpload) ([]NumberedUpload, int) {
	const slots = maxDailyIndex + 1
	if day[0].PlaylistPosition > 0 {
		return day[:min(len(day), slots)], 0
	}
	if len(day) > slots {
		day = day[len(day)-slots:]
	}
	return day, slots - len(day)
}
