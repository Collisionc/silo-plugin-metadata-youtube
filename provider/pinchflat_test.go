package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func localFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func nfoEpisode(id string, number int) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8" standalone="yes" ?>
<episodedetails>
    <uniqueid type="other">wrong000001</uniqueid>
    <uniqueid type="youtube" default="true">%s</uniqueid>
    <season>2024</season>
    <episode>%06d</episode>
</episodedetails>`, id, number)
}

func TestPinchflatLocalNumbers(t *testing.T) {
	p, api := newTestProvider(t)
	p.mode = Pinchflat
	dir := t.TempDir()
	const stem = "S2024E010299 - Second that day"
	file := localFile(t, dir, stem+".mkv", "")
	// The title says late, but the ID is the earlier video. Its number
	// must be reserved before filling in the other upload's position.
	localFile(t, dir, stem+".nfo", nfoEpisode("0bNNs5GTru0", 10299))
	get := func(mode SeasonMode, season int) []Episode {
		t.Helper()
		episodes, err := p.EpisodesIn(t.Context(), channelID, season, mode)
		if err != nil || len(episodes) < 2 {
			t.Fatalf("episodes = %+v, err = %v", episodes, err)
		}
		return episodes
	}
	check := func(first, second string) {
		t.Helper()
		got := get(Pinchflat, 2024)
		if len(got) != 2 || got[0].VideoID != first || got[0].Number != 10298 ||
			got[1].VideoID != second || got[1].Number != 10299 {
			t.Errorf("episodes = %+v, want 10298=%s 10299=%s", got, first, second)
		}
	}
	check("0bNNs5GTru0", "lateday0102") // no series path yet
	p.RememberSeriesFile(channelID, file)
	check("lateday0102", "0bNNs5GTru0")
	alternate := get(SeasonsByYear, 2024)
	if alternate[0].Number != 10201 || alternate[0].Default == nil || alternate[0].Default.Number != 10299 ||
		alternate[1].Number != 10202 || alternate[1].Default == nil || alternate[1].Default.Number != 10298 {
		t.Errorf("default coordinates for year order: %+v", alternate)
	}
	if api.count("playlistItems") != 2 || api.count("videos") != 1 {
		t.Error("local matching caused extra API calls")
	}
	for _, ep := range get(SingleSeason, 1) {
		if ep.VideoID == "0bNNs5GTru0" && (ep.Default == nil || ep.Default.Season != 2024 || ep.Default.Number != 10299) {
			t.Errorf("default coordinates for single season: %+v", ep)
		}
	}
	// Reread the file even while the YouTube listing is cached.
	localFile(t, dir, stem+".nfo", nfoEpisode("lateday0102", 10299))
	check("0bNNs5GTru0", "lateday0102")
	localFile(t, dir, stem+".nfo", nfoEpisode("0bNNs5GTru0", 10299))
	check("lateday0102", "0bNNs5GTru0")
	// A different source listing the very same videos must be independent.
	other, err := p.Episodes(t.Context(), uploadsID, 2024)
	if err != nil || len(other) != 2 || other[0].VideoID != "0bNNs5GTru0" {
		t.Errorf("unrelated directory applied to second source: %+v, %v", other, err)
	}
}

func TestPinchflatPlaylistAsAlternate(t *testing.T) {
	p, _ := newTestProvider(t)
	dir := t.TempDir()
	file := localFile(t, dir, "s2024e010200 - Marios WINTER run!.webm", "")
	p.RememberSeriesFile(playlistID, file)
	// The first listed video must skip 00, already claimed by title.
	got, err := p.EpisodesIn(t.Context(), playlistID, 2024, Pinchflat)
	if err != nil || len(got) != 2 || got[0].VideoID != "0bNNs5GTru0" || got[0].Number != 10200 ||
		got[0].Default == nil || got[0].Default.Number != 10201 || got[1].Number != 10201 || got[1].VideoID != "lateday0102" {
		t.Fatalf("playlist = %+v, err = %v", got, err)
	}
	original, err := p.Episodes(t.Context(), playlistID, 2024)
	if err != nil || len(original) != 2 || original[0].Number != 10201 || original[1].Number != 10202 {
		t.Errorf("year order changed: %+v, %v", original, err)
	}
}

func TestPinchflatBadSidecarsFallBackToTitle(t *testing.T) {
	for name, data := range map[string]string{
		"malformed": "<episodedetails>",
		"wrong ID":  nfoEpisode("not-an-id", 10297),
		"stale":     nfoEpisode("lateday0102", 10298),
		"oversize":  nfoEpisode("lateday0102", 10297) + strings.Repeat(" ", 256<<10),
		"show":      strings.ReplaceAll(nfoEpisode("lateday0102", 10297), "episodedetails", "tvshow"),
	} {
		t.Run(name, func(t *testing.T) {
			p, _ := newTestProvider(t)
			p.mode = Pinchflat
			dir := t.TempDir()
			const stem = "s2024e010297 - Mario’s Winter Run"
			p.RememberSeriesFile(channelID, localFile(t, dir, stem+".MP4", ""))
			localFile(t, dir, stem+".nfo", data)
			localFile(t, dir, "s2024e010299 - Removed.nfo", nfoEpisode("deleted1234", 10299))
			localFile(t, dir, "s2024e010295 - Second that day.jpg", "")
			got, err := p.Episodes(t.Context(), channelID, 2024)
			if err != nil || len(got) != 2 || got[0].Number != 10297 || got[0].VideoID != "0bNNs5GTru0" ||
				got[1].Number != 10299 || got[1].VideoID != "lateday0102" {
				t.Errorf("episodes = %+v, err = %v", got, err)
			}
		})
	}
}

func onJan2(index int, title, videoID string) pinchflatFile {
	return pinchflatFile{EpisodeNumber{2024, 10200 + index}, title, videoID}
}

func TestPinchflatReservations(t *testing.T) {
	uploads := []Upload{
		{VideoID: "A", Title: "Same title!", Published: at("2024-01-02T10:00:00Z")},
		{VideoID: "B", Title: "Same Title", Published: at("2024-01-02T12:00:00Z")},
		{VideoID: "C", Title: "Other", Published: at("2024-01-02T14:00:00Z")},
	}
	for _, tc := range []struct {
		name  string
		files []pinchflatFile
		want  map[string]int
	}{
		{"ambiguous title", []pinchflatFile{onJan2(26, "sametitle", "")},
			map[string]int{"A": 97, "B": 98, "C": 99}},
		{"removed video", []pinchflatFile{onJan2(99, "other", "gone")},
			map[string]int{"A": 96, "B": 97, "C": 98}},
		{"conflict", []pinchflatFile{onJan2(99, "", "A"), onJan2(99, "", "B")},
			map[string]int{"A": 96, "B": 97, "C": 98}},
		{"mixed", []pinchflatFile{onJan2(99, "", "A"), onJan2(98, "other", "")},
			map[string]int{"A": 99, "B": 97, "C": 98}},
		{"exact wins", []pinchflatFile{onJan2(99, "other", ""), onJan2(99, "", "B")},
			map[string]int{"A": 97, "B": 99, "C": 98}},
		{"downloaded twice", []pinchflatFile{onJan2(99, "", "A"), onJan2(98, "", "A")},
			map[string]int{"A": 98, "B": 96, "C": 97}},
		{"downloaded twice without NFOs", []pinchflatFile{onJan2(40, "other", ""), onJan2(41, "other", "")},
			map[string]int{"A": 98, "B": 99, "C": 40}},
		{"duplicate titles occupy both numbers", []pinchflatFile{onJan2(98, "other", ""), onJan2(99, "other", "")},
			map[string]int{"A": 96, "B": 97, "C": 98}},
		{"title duplicates an NFO", []pinchflatFile{onJan2(98, "other", ""), onJan2(99, "", "C")},
			map[string]int{"A": 96, "B": 97, "C": 99}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 2 {
				day := numberByFiles(datedUploads(uploads, time.UTC, Pinchflat), tc.files)
				if len(day) != len(tc.want) {
					t.Fatalf("got %d uploads, want %d", len(day), len(tc.want))
				}
				for _, video := range day {
					if video.Episode != 10200+tc.want[video.VideoID] {
						t.Errorf("%s: got %d, want index %d", video.VideoID, video.Episode, tc.want[video.VideoID])
					}
				}
				slices.Reverse(tc.files)
			}
		})
	}
}

func TestPinchflatFullDayKeepsConfirmedNumbers(t *testing.T) {
	start := at("2024-01-02T00:00:00Z")
	var uploads []Upload
	for i := range 100 {
		uploads = append(uploads, Upload{VideoID: fmt.Sprint(i), Published: start.Add(time.Duration(i) * time.Minute)})
	}
	day := numberByFiles(datedUploads(uploads, time.UTC, Pinchflat), []pinchflatFile{onJan2(0, "", "removed"), onJan2(99, "", "0")})
	if len(day) != 99 {
		t.Fatalf("got %d results with one of 100 reserved for a removed video", len(day))
	}
	seen := make(map[int]string)
	for _, video := range day {
		if video.Episode <= 10200 || video.Episode > 10299 || seen[video.Episode] != "" {
			t.Fatalf("duplicate or out of range: %+v", video)
		}
		seen[video.Episode] = video.VideoID
	}
	if seen[10299] != "0" {
		t.Errorf("confirmed upload lost its number: %+v", seen)
	}
}

// The oldest channel upload and the last playlist entry would each be
// outside the first 100 guesses. Their NFO still has priority.
func TestPinchflatMatchesBeforeApplyingTheDailyLimit(t *testing.T) {
	start := at("2024-01-02T00:00:00Z")
	var items []any
	for i := range 101 {
		items = append(items, item(fmt.Sprintf("video%06d", i), "Upload", start.Add(time.Duration(i)*time.Minute).Format(time.RFC3339), "public"))
	}
	for _, tc := range []struct {
		id, exact string
		mode      SeasonMode
	}{
		{channelID, "video000000", Pinchflat},
		{playlistID, "video000100", Pinchflat},
		{channelID, "video000000", SeasonsByYear},
		{playlistID, "video000100", SingleSeason},
	} {
		t.Run(tc.id+"/"+string(tc.mode), func(t *testing.T) {
			p, fake := newTestProvider(t)
			p.mode = tc.mode
			warns := warnings(p)
			fake.page = func(token string) map[string]any {
				switch token {
				case "":
					return map[string]any{"items": items[:50], "nextPageToken": "2"}
				case "2":
					return map[string]any{"items": items[50:100], "nextPageToken": "3"}
				default:
					return map[string]any{"items": items[100:]}
				}
			}
			dir := t.TempDir()
			p.RememberSeriesFile(tc.id, localFile(t, dir, "s2024e010242 - Upload.mp4", ""))
			localFile(t, dir, "s2024e010242 - Upload.nfo", nfoEpisode(tc.exact, 10242))
			got, err := p.EpisodesIn(t.Context(), tc.id, 2024, Pinchflat)
			if err != nil || len(got) != 100 {
				t.Fatalf("got %d uploads, err = %v", len(got), err)
			}
			for i, episode := range got {
				if episode.Number != 10200+i || i == 42 && episode.VideoID != tc.exact {
					t.Errorf("index %d: %+v", i, episode)
				}
			}
			if len(*warns) == 0 || !strings.Contains((*warns)[0], "two-digit") {
				t.Errorf("warnings = %q, want a daily limit warning", *warns)
			}
		})
	}
}

func TestPinchflatConcurrentSeasons(t *testing.T) {
	p, _ := newTestProvider(t)
	p.mode = Pinchflat
	root := t.TempDir()
	for _, year := range []string{"2023", "2024"} {
		if err := os.Mkdir(filepath.Join(root, "Season "+year), 0755); err != nil {
			t.Fatal(err)
		}
	}
	first := localFile(t, filepath.Join(root, "Season 2023"), "s2023e123195 - New Year's Eve.mp4", "")
	localFile(t, filepath.Join(root, "Season 2024"), "s2024e010299 - Mario's Winter Run.mp4", "")
	p.RememberSeriesFile(channelID, first)
	for year, want := range map[int]map[string]int{
		2023: {"deleted1234": 60199, "dec31video1": 123195},
		2024: {"lateday0102": 10298, "0bNNs5GTru0": 10299},
		2025: {"newestvid01": 102199},
	} {
		t.Run(fmt.Sprint(year), func(t *testing.T) {
			t.Parallel()
			got, err := p.Episodes(t.Context(), channelID, year)
			if err != nil || len(got) != len(want) {
				t.Fatalf("year %d: %+v, %v", year, got, err)
			}
			for _, ep := range got {
				if ep.Season != year || ep.Number != want[ep.VideoID] {
					t.Errorf("year %d: %+v", year, ep)
				}
			}
		})
	}
}
