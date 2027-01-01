package provider

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// memoryFolders is a FolderStore that outlives a Provider, as Silo's does.
type memoryFolders struct {
	mu     sync.Mutex
	series map[string][]string
	err    error
}

func (m *memoryFolders) Folders(_ context.Context, id string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.series[id], m.err
}

func (m *memoryFolders) UpdateFolders(_ context.Context, id string, update func([]string) []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	if m.series == nil {
		m.series = make(map[string][]string)
	}
	m.series[id] = update(m.series[id])
	return nil
}

func (m *memoryFolders) fail(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.err = err
}

// pinchflatLibrary is a provider in Pinchflat order and a series folder whose
// two videos of January 2nd are numbered the other way round than YouTube's
// listing would number them: the earlier one was discovered first.
func pinchflatLibrary(t *testing.T) (p *Provider, store *memoryFolders, folder, file string) {
	t.Helper()
	p, _ = newTestProvider(t)
	store = &memoryFolders{}
	p.mode, p.folderStore = Pinchflat, store
	folder = filepath.Join(t.TempDir(), "Brain Break Land")
	season := filepath.Join(folder, "Season 2024")
	if err := os.MkdirAll(season, 0755); err != nil {
		t.Fatal(err)
	}
	localFile(t, season, "s2024e010298 - Second that day.nfo", nfoEpisode("lateday0102", 10298))
	localFile(t, season, "s2024e010298 - Second that day.mp4", "")
	localFile(t, season, "s2024e010299 - Winter Run.nfo", nfoEpisode("0bNNs5GTru0", 10299))
	return p, store, folder, localFile(t, season, "s2024e010299 - Winter Run.mp4", "")
}

// restarted is the plugin's next process: the same Silo, nothing remembered.
func restarted(p *Provider) *Provider {
	next := New(p.yt, p.loc, WithSeasonMode(p.mode), WithFolderStore(p.folderStore))
	next.now = p.now
	return next
}

// wantNumbers checks the episodes of 2024, as their numbers and videos.
func wantNumbers(t *testing.T, p *Provider, when string, want map[int]string) {
	t.Helper()
	episodes, err := p.Episodes(t.Context(), channelID, 2024)
	if err != nil {
		t.Errorf("%s: %v", when, err)
		return
	}
	got := make(map[int]string)
	for _, episode := range episodes {
		got[episode.Number] = episode.VideoID
	}
	if len(got) != len(want) || len(episodes) != len(want) {
		t.Errorf("%s: episodes = %v, want %v", when, got, want)
		return
	}
	for number, id := range want {
		if got[number] != id {
			t.Errorf("%s: episodes = %v, want %v", when, got, want)
			return
		}
	}
}

var asOnDisk = map[int]string{10298: "lateday0102", 10299: "0bNNs5GTru0"}

// Silo refreshes one season without naming a file, long after the series'
// refresh or in the plugin's next process. The numbers must be the same.
func TestPinchflatNumbersOutliveTheSeriesRefresh(t *testing.T) {
	p, _, _, file := pinchflatLibrary(t)
	p.RememberSeriesFile(channelID, file)
	wantNumbers(t, p, "series refresh", asOnDisk)
	later := time.Now().Add(30 * 24 * time.Hour)
	p.now = func() time.Time { return later }
	wantNumbers(t, p, "a month later", asOnDisk)
	wantNumbers(t, restarted(p), "after a restart", asOnDisk)
}

// More series than any cache holds must not push a folder out.
func TestPinchflatFoldersAreNotEvicted(t *testing.T) {
	p, _, folder, file := pinchflatLibrary(t)
	p.folderStore = nil
	p.RememberSeriesFile(channelID, file)
	for i := range maxCachedSeries + 1 {
		p.RememberSeriesFile("UC"+strings.Repeat("x", 1+i%20)+time.Duration(i).String(), file)
	}
	if got, err := p.foldersOf(t.Context(), channelID); err != nil || !slices.Equal(got, []string{folder}) {
		t.Errorf("folders = %q, %v", got, err)
	}
}

// Not knowing is not the same as there being no folder: an answer from the
// listing would put the two videos' details on each other's file.
func TestPinchflatStoreFailure(t *testing.T) {
	p, store, _, file := pinchflatLibrary(t)
	down := errors.New("store is down")
	store.fail(down)
	if episodes, err := p.Episodes(t.Context(), channelID, 2024); !errors.Is(err, ErrFilesUnread) || !errors.Is(err, down) {
		t.Errorf("nothing known: episodes = %+v, err = %v", episodes, err)
	}
	// An alternate order carries the Pinchflat numbers, so it needs them too.
	if episodes, err := p.EpisodesIn(t.Context(), channelID, 2024, SeasonsByYear); !errors.Is(err, ErrFilesUnread) {
		t.Errorf("year order: episodes = %+v, err = %v", episodes, err)
	}
	if seasons, err := p.Seasons(t.Context(), channelID); !errors.Is(err, ErrFilesUnread) {
		t.Errorf("seasons = %+v, %v: the listing alone can miss a season", seasons, err)
	}

	p.RememberSeriesFile(channelID, file)
	if got, err := p.SeriesDetail(t.Context(), channelID); got != nil || !errors.Is(err, ErrFilesUnread) || !errors.Is(err, down) {
		t.Errorf("unpersisted folder: detail = %+v, err = %v", got, err)
	}
	if episodes, err := p.Episodes(t.Context(), channelID, 2024); len(episodes) != 0 || !errors.Is(err, ErrFilesUnread) {
		t.Errorf("unpersisted folder: episodes = %+v, err = %v", episodes, err)
	}
	other := t.TempDir()
	localFile(t, other, "s2024e010298 - Winter Run.nfo", nfoEpisode("0bNNs5GTru0", 10298))
	p.RememberSeriesFile(channelID, localFile(t, other, "s2024e010298 - Winter Run.mp4", ""))
	if _, err := p.Episodes(t.Context(), channelID, 2024); !errors.Is(err, ErrFilesUnread) {
		t.Errorf("unpersisted second folder: err = %v", err)
	}
	store.fail(nil)
	wantNumbers(t, p, "store back", asOnDisk)
	if len(store.series[channelID]) != 2 {
		t.Errorf("stored folders = %v, want both pending folders", store.series[channelID])
	}
	wantNumbers(t, restarted(p), "after a restart", asOnDisk)
}

// One mounted library is not evidence that a second one has been removed.
func TestPinchflatTemporaryOutageKeepsBothFolders(t *testing.T) {
	p, store, folder, file := pinchflatLibrary(t)
	other := t.TempDir()
	otherFile := localFile(t, other, "s2025e102199 - Newest.mp4", "")
	p.RememberSeriesFile(channelID, file)
	p.RememberSeriesFile(channelID, otherFile)
	wantNumbers(t, p, "both mounted", asOnDisk)
	offline := folder + ".offline"
	if err := os.Rename(folder, offline); err != nil {
		t.Fatal(err)
	}
	for _, current := range []*Provider{p, restarted(p)} {
		current.RememberSeriesFile(channelID, otherFile)
		if got, err := current.Episodes(t.Context(), channelID, 2024); len(got) != 0 || !errors.Is(err, ErrFilesUnread) {
			t.Fatalf("while offline: episodes = %+v, err = %v", got, err)
		}
		if got := store.series[channelID]; !slices.Equal(got, []string{folder, other}) {
			t.Fatalf("stored folders while offline = %q", got)
		}
	}
	if err := os.Rename(offline, folder); err != nil {
		t.Fatal(err)
	}
	wantNumbers(t, restarted(p), "restored without another path", asOnDisk)
}

// The disk is away, or the folder was renamed and no series refresh has come.
func TestPinchflatUnreadableFolder(t *testing.T) {
	p, store, folder, file := pinchflatLibrary(t)
	p.RememberSeriesFile(channelID, file)
	wantNumbers(t, p, "series refresh", asOnDisk)
	renamed := folder + " (renamed)"
	if err := os.Rename(folder, renamed); err != nil {
		t.Fatal(err)
	}
	if episodes, err := p.Episodes(t.Context(), channelID, 2024); !errors.Is(err, ErrFilesUnread) {
		t.Errorf("episodes = %+v, err = %v; want ErrFilesUnread", episodes, err)
	}
	p.RememberSeriesFile(channelID, file) // Silo has not noticed either
	if _, err := p.Episodes(t.Context(), channelID, 2024); !errors.Is(err, ErrFilesUnread) {
		t.Errorf("err = %v, want ErrFilesUnread", err)
	}
	p.RememberSeriesFile(channelID, filepath.Join(renamed, "Season 2024", filepath.Base(file)))
	wantNumbers(t, p, "after the series refresh", asOnDisk)
	if got := store.series[channelID]; !slices.Equal(got, []string{renamed}) {
		t.Errorf("stored folders = %q, want only the new one", got)
	}
}

// Silo names the series' oldest file, whatever that is.
func TestPinchflatSeriesFileIsNotAPinchflatOne(t *testing.T) {
	for _, name := range []string{
		"2023-12-31 - New Year's Eve [dec31video1].mkv",
		filepath.Join("Season 1", "S01E01 - Trailer.mkv"),
		filepath.Join("Season 2019", "notes.mkv"),
	} {
		p, _, folder, _ := pinchflatLibrary(t)
		p.RememberSeriesFile(channelID, filepath.Join(folder, name))
		wantNumbers(t, p, name, asOnDisk)
	}
}

// One channel in two libraries: a refresh of the one must not lose the other.
func TestPinchflatTwoFoldersOfOneChannel(t *testing.T) {
	p, store, folder, file := pinchflatLibrary(t)
	p.RememberSeriesFile(channelID, file)
	wantNumbers(t, p, "first library", asOnDisk)

	dated := t.TempDir()
	p.RememberSeriesFile(channelID, localFile(t, dated, "2024-01-02 - Winter Run [0bNNs5GTru0].mkv", ""))
	wantNumbers(t, p, "a library with dated files refreshed", asOnDisk)

	// A second Pinchflat folder that numbers the day the other way round, and
	// has a day the first has not.
	other := t.TempDir()
	localFile(t, other, "s2024e010298 - Winter Run.nfo", nfoEpisode("0bNNs5GTru0", 10298))
	localFile(t, other, "s2024e010298 - Winter Run.mp4", "")
	localFile(t, other, "s2023e060142 - Deleted video.mp4", "")
	p.RememberSeriesFile(channelID, filepath.Join(other, "s2024e010298 - Winter Run.mp4"))
	wantNumbers(t, p, "a folder that disagrees refreshed", asOnDisk)
	wantNumbers(t, restarted(p), "after a restart", asOnDisk)
	if got := store.series[channelID]; !slices.Equal(got, []string{folder, dated, other}) {
		t.Errorf("stored folders = %q", got)
	}
	if got, err := p.Episodes(t.Context(), channelID, 2023); err != nil || len(got) != 2 || got[0].Number != 60142 {
		t.Errorf("2023 = %+v, %v; want the second folder's number for its own day", got, err)
	}
}

func TestPinchflatSameDayInMultipleFolders(t *testing.T) {
	p, _, _, _ := pinchflatLibrary(t)
	first, second := t.TempDir(), t.TempDir()
	p.RememberSeriesFile(channelID, localFile(t, first, "s2024e010299 - Old title.mp4", ""))
	p.RememberSeriesFile(channelID, localFile(t, second, "s2024e010298 - Second that day.mp4", ""))
	localFile(t, second, "s2024e010298 - Second that day.nfo", nfoEpisode("lateday0102", 10298))
	wantNumbers(t, p, "different numbers", asOnDisk)

	// An exact ID in a later folder also wins over an earlier title that
	// claims the same number.
	localFile(t, first, "s2024e010298 - Mario's Winter Run.mp4", "")
	wantNumbers(t, restarted(p), "NFO over title", asOnDisk)
}

// A library in another order does not use the folder, so nothing is stored
// until a series is asked for in Pinchflat order.
func TestPinchflatFolderIsStoredWhenUsed(t *testing.T) {
	p, store, folder, file := pinchflatLibrary(t)
	p.mode = SeasonsByYear
	p.RememberSeriesFile(channelID, file)
	if _, err := p.Episodes(t.Context(), channelID, 2024); err != nil || len(store.series) != 0 {
		t.Errorf("stored = %v, %v; want nothing", store.series, err)
	}
	if _, err := p.EpisodesIn(t.Context(), channelID, 2024, Pinchflat); err != nil || !slices.Equal(store.series[channelID], []string{folder}) {
		t.Errorf("stored = %v, %v; want %q", store.series, err, folder)
	}
}

func TestSeriesFolder(t *testing.T) {
	root := filepath.VolumeName(t.TempDir()) + string(filepath.Separator)
	for path, want := range map[string]string{
		"":                                    "",
		filepath.Join("Channel", "a.mp4"):     "",
		filepath.Join(root, "a.mp4"):          "",
		filepath.Join(root, "Channel", "a.b"): filepath.Join(root, "Channel"),
		filepath.Join(root, "Channel", "season 2024", "a.mp4"): filepath.Join(root, "Channel"),
		filepath.Join(root, "Channel", "Season 0", "a.mp4"):    filepath.Join(root, "Channel"),
		filepath.Join(root, "Season 2024", "a.mp4"):            "",
	} {
		if got := seriesFolder(path); got != want {
			t.Errorf("seriesFolder(%q) = %q, want %q", path, got, want)
		}
	}
}

// yt-dlp dates a premiere or stream by its upload, YouTube by when it was
// published: the NFO still says which video the file is.
func TestPinchflatNFOOnAnotherDate(t *testing.T) {
	p, _, folder, file := pinchflatLibrary(t)
	season := filepath.Dir(file)
	for _, name := range []string{"s2024e010298 - Second that day", "s2024e010299 - Winter Run"} {
		for _, ext := range []string{".nfo", ".mp4"} {
			if err := os.Remove(filepath.Join(season, name+ext)); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The listing has both on January 2nd, 2024.
	localFile(t, season, "s2024e010399 - Winter Run.mp4", "")
	localFile(t, season, "s2024e010399 - Winter Run.nfo", nfoEpisode("0bNNs5GTru0", 10399))
	old := filepath.Join(folder, "Season 2022")
	if err := os.Mkdir(old, 0755); err != nil {
		t.Fatal(err)
	}
	localFile(t, old, "s2022e123199 - Second that day.mp4", "")
	localFile(t, old, "s2022e123199 - Second that day.nfo", strings.ReplaceAll(nfoEpisode("lateday0102", 123199), "2024", "2022"))
	p.RememberSeriesFile(channelID, file)

	wantNumbers(t, p, "2024", map[int]string{10399: "0bNNs5GTru0"})
	got, err := p.Episodes(t.Context(), channelID, 2022)
	if err != nil || len(got) != 1 || got[0].VideoID != "lateday0102" || got[0].Number != 123199 || got[0].AirDate != "2024-01-02" {
		t.Errorf("2022 = %+v, %v", got, err)
	}
	// Silo asks for the seasons it is told of, and for no episode twice.
	seasons, err := p.Seasons(t.Context(), channelID)
	if err != nil || len(seasons) != 4 || seasons[0].Number != 2022 || seasons[0].Count != 1 {
		t.Errorf("seasons = %+v, %v", seasons, err)
	}
	detail, err := p.SeriesDetail(t.Context(), channelID)
	if err != nil || detail.Seasons != len(seasons) || !slices.Equal(detail.Years, []int{2023, 2024, 2025}) ||
		detail.FirstAirDate != "2023-06-01" || detail.LastAirDate != "2025-10-21" {
		t.Errorf("series = %+v, %v: count the four seasons and preserve the publication dates", detail, err)
	}
	all, err := p.Episodes(t.Context(), channelID, 0)
	if err != nil || len(all) != 5 {
		t.Errorf("all = %+v, %v; want each of the 5 videos once", all, err)
	}
	// The other order says where its episodes are in this one.
	year, err := p.EpisodesIn(t.Context(), channelID, 2024, SeasonsByYear)
	if err != nil || len(year) != 2 || year[1].Default == nil || *year[1].Default != (EpisodeNumber{2022, 123199}) {
		t.Errorf("year order = %+v, %v", year, err)
	}
}

// Of two files of one video, the one on the date YouTube has keeps it.
func TestPinchflatDuplicateOnAnotherDate(t *testing.T) {
	uploads := []Upload{{VideoID: "A", Published: at("2024-01-02T10:00:00Z")}}
	files := []pinchflatFile{{EpisodeNumber{2023, 10199}, "", "A"}, onJan2(99, "", "A")}
	for range 2 {
		got := numberByFiles(datedUploads(uploads, time.UTC, Pinchflat), files)
		if len(got) != 1 || got[0].Season != 2024 || got[0].Episode != 10299 {
			t.Errorf("got %+v", got)
		}
		slices.Reverse(files)
	}
}

// Pinchflat writes a description into the NFO as it is.
func TestPinchflatNFOWithForbiddenCharacters(t *testing.T) {
	for name, plot := range map[string]string{
		"vertical tab": "a\x0bb", "null": "a\x00b", "escape": "\x1b[0m", "noncharacter": "a\uffffb", "broken UTF-8": "a\xff\xfeb",
	} {
		data := strings.Replace(nfoEpisode("0bNNs5GTru0", 10299), "<season>", "<plot>"+plot+"</plot><season>", 1)
		if id, number := parseNFO([]byte(data)); id != "0bNNs5GTru0" || number != (EpisodeNumber{2024, 10299}) {
			t.Errorf("%s: id = %q, number = %+v", name, id, number)
		}
	}
}

// Stable timestamps are trusted only for the lifetime of a cache entry.
func TestPinchflatNFOIsReadOnce(t *testing.T) {
	p, _ := newTestProvider(t)
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	read := func(id string, modified time.Time) string {
		t.Helper()
		path := localFile(t, dir, "a.nfo", nfoEpisode(id, 10299))
		if err := os.Chtimes(path, modified, modified); err != nil {
			t.Fatal(err)
		}
		got, err := p.nfoVideoID(root, "a.nfo", EpisodeNumber{2024, 10299})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	hourAgo := time.Now().Add(-time.Hour)
	if got := read("0bNNs5GTru0", hourAgo); got != "0bNNs5GTru0" {
		t.Fatalf("id = %q", got)
	}
	if got := read("lateday0102", hourAgo); got != "0bNNs5GTru0" {
		t.Errorf("same size and time: id = %q, want the one read before", got)
	}
	if got := read("lateday0102", hourAgo.Add(time.Minute)); got != "lateday0102" {
		t.Errorf("newer file: id = %q", got)
	}
	// A time this recent can hide a second write, so it is not relied on.
	now := time.Now()
	read("0bNNs5GTru0", now)
	if got := read("dec31video1", now); got != "dec31video1" {
		t.Errorf("written twice just now: id = %q", got)
	}
	read("0bNNs5GTru0", hourAgo)
	later := p.now().Add(detailTTL)
	p.now = func() time.Time { return later }
	if got := read("lateday0102", hourAgo); got != "lateday0102" {
		t.Errorf("same size and time after expiry: id = %q", got)
	}
}

// An NFO that cannot be read is said so, and its video goes by its title.
func TestPinchflatUnreadableNFO(t *testing.T) {
	p, _, _, file := pinchflatLibrary(t)
	nfo := strings.TrimSuffix(file, ".mp4") + ".nfo"
	if err := os.Chmod(nfo, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(nfo); err == nil {
		t.Skip("this user can read a file without permissions")
	}
	var warnings []string
	p.warn = func(msg string, _ ...any) { warnings = append(warnings, msg) }
	p.RememberSeriesFile(channelID, file)
	// "Winter Run" is not the whole title, so the listing's order is left.
	wantNumbers(t, p, "one NFO unreadable", asOnDisk)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "NFO files could not be read") {
		t.Errorf("warnings = %q, want one about the NFO", warnings)
	}
}
