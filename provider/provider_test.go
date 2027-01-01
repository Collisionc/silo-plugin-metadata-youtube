package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/collisionc/silo-plugin-metadata-youtube/youtube"
)

const (
	testKey     = "test-key"
	channelID   = "UCA94TZluH5eQtkQpaCZQfRw"
	uploadsID   = "UUA94TZluH5eQtkQpaCZQfRw"
	playlistID  = "PL22J3VaeABQD_IZs7y60I3lUrrFTzkpat"
	bannerImage = "https://yt3.googleusercontent.com/banner"
	// underscoreChannelID has an underscore, which Silo turns into a space
	// before it searches.
	underscoreChannelID = "UC8WBLj_aquoUjJkXPXMC5aA"
)

// fakeYouTube serves canned API answers and counts calls per resource.
type fakeYouTube struct {
	mu    sync.Mutex
	calls map[string]int
	// quota makes every call answer 403 quotaExceeded.
	quota bool
	// noSearchHits makes a channel search find nothing.
	noSearchHits bool
	// gate, when set, holds playlistItems and videos calls until it closes.
	gate chan struct{}
	// gone are video IDs YouTube does not know, besides "deleted1234".
	gone map[string]bool
	// newUpload puts one more video first on the uploads playlist.
	newUpload bool
	// noTotals leaves a playlist's size out of its pages.
	noTotals bool
	// page overrides the normal playlist response. A nil result means 404.
	page func(token string) map[string]any
	// kids marks the channel made for kids.
	kids bool
	// keywords are the channel's own.
	keywords string
	// kidsVideos and ageRestricted mark videos made for kids and videos
	// YouTube restricts to adults.
	kidsVideos, ageRestricted map[string]bool
}

// holdListings makes playlistItems and videos calls wait until the returned
// function is called (or the test ends).
func (f *fakeYouTube) holdListings(t *testing.T) (release func()) {
	gate := make(chan struct{})
	f.mu.Lock()
	f.gate = gate
	f.mu.Unlock()
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	return release
}

// set changes the fake's switches while its server may be answering.
func (f *fakeYouTube) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *fakeYouTube) count(resource string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[resource]
}

func (f *fakeYouTube) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	resource := strings.TrimPrefix(r.URL.Path, "/")
	f.mu.Lock()
	f.calls[resource]++
	quota := f.quota
	gate := f.gate
	f.mu.Unlock()
	if gate != nil && (resource == "playlistItems" || resource == "videos") {
		<-gate
	}
	if r.URL.Query().Get("key") != testKey {
		http.Error(w, `{"error":{"code":400,"message":"API key not valid","errors":[{"reason":"badRequest"}]}}`, http.StatusBadRequest)
		return
	}
	if quota {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":403,"message":"The request cannot be completed because you have exceeded your quota.","errors":[{"reason":"quotaExceeded"}]}}`))
		return
	}
	q := r.URL.Query()
	var body any
	switch resource {
	case "channels":
		items := []any{}
		requested := "," + q.Get("id") + ","
		if strings.Contains(requested, ","+channelID+",") || q.Get("forHandle") == "@brainbreakland" {
			ch := channelJSON()
			f.mu.Lock()
			ch["status"] = map[string]any{"madeForKids": f.kids}
			ch["brandingSettings"].(map[string]any)["channel"] = map[string]any{"keywords": f.keywords}
			f.mu.Unlock()
			items = append(items, ch)
		}
		if strings.Contains(requested, ","+underscoreChannelID+",") {
			ch := channelJSON()
			ch["id"] = underscoreChannelID
			ch["snippet"].(map[string]any)["title"] = "Matthew Wood (PE & Brain Breaks)"
			ch["contentDetails"] = map[string]any{"relatedPlaylists": map[string]any{"uploads": "UU8WBLj_aquoUjJkXPXMC5aA"}}
			items = append(items, ch)
		}
		body = map[string]any{"items": items}
	case "search":
		body = map[string]any{"items": []any{
			map[string]any{"id": map[string]any{"kind": "youtube#channel", "channelId": channelID}},
			map[string]any{"id": map[string]any{"kind": "youtube#channel", "channelId": "UCgone000000000000000000"}},
		}}
		f.mu.Lock()
		if f.noSearchHits {
			body = map[string]any{"items": []any{}}
		}
		f.mu.Unlock()
	case "playlists":
		if q.Get("id") == playlistID {
			body = map[string]any{"items": []any{map[string]any{
				"id": playlistID,
				"snippet": map[string]any{
					"title": "Fitness Runs", "description": "A playlist", "channelId": channelID,
					"channelTitle": "Brain Break Land", "publishedAt": "2022-01-01T00:00:00Z",
					"thumbnails": map[string]any{"high": map[string]any{"url": "https://i.ytimg.com/pl.jpg"}},
				},
			}}}
		} else {
			body = map[string]any{"items": []any{}}
		}
	case "playlistItems":
		f.mu.Lock()
		override := f.page
		f.mu.Unlock()
		if override != nil {
			page := override(q.Get("pageToken"))
			if page == nil {
				http.Error(w, `{"error":{"code":404,"message":"Playlist not found","errors":[{"reason":"playlistNotFound"}]}}`, http.StatusNotFound)
				return
			}
			body = page
			break
		}
		page := playlistPage(q.Get("playlistId"), q.Get("pageToken"))
		f.mu.Lock()
		total := 6
		if f.newUpload && len(page["items"].([]any)) > 0 {
			total++
			if q.Get("pageToken") == "" {
				page["items"] = append([]any{item("brandnew001", "Brand new", "2025-11-01T10:00:00Z", "public")}, page["items"].([]any)...)
			}
		}
		if !f.noTotals && len(page["items"].([]any)) > 0 {
			page["pageInfo"] = map[string]any{"totalResults": total}
		}
		f.mu.Unlock()
		body = page
	case "videos":
		var items []any
		for _, id := range strings.Split(q.Get("id"), ",") {
			f.mu.Lock()
			gone, kids, restricted := f.gone[id], f.kidsVideos[id], f.ageRestricted[id]
			f.mu.Unlock()
			if id == "deleted1234" || gone {
				continue
			}
			details := map[string]any{"duration": "PT5M14S"}
			if restricted {
				details["contentRating"] = map[string]any{"ytRating": "ytAgeRestricted"}
			}
			items = append(items, map[string]any{
				"id": id,
				"snippet": map[string]any{
					"title": "Full title of " + id, "description": "About " + id + "\n",
					"publishedAt": "2024-01-02T13:00:01Z",
					"channelId":   channelID, "channelTitle": "Brain Break Land",
					"thumbnails": map[string]any{
						"high":   map[string]any{"url": "https://i.ytimg.com/vi/" + id + "/hqdefault.jpg", "width": 480, "height": 360},
						"maxres": map[string]any{"url": "https://i.ytimg.com/vi/" + id + "/maxresdefault.jpg", "width": 1280, "height": 720},
					},
				},
				"contentDetails": details,
				"status":         map[string]any{"privacyStatus": "public", "madeForKids": kids},
			})
		}
		body = map[string]any{"items": items}
	default:
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func channelJSON() map[string]any {
	return map[string]any{
		"id": channelID,
		"snippet": map[string]any{
			"title": "Brain Break Land", "description": "Fitness runs for kids.\n",
			"publishedAt": "2021-05-01T00:00:00Z",
			"thumbnails": map[string]any{
				"default": map[string]any{"url": "https://yt3.ggpht.com/avatar=s88"},
				"high":    map[string]any{"url": "https://yt3.ggpht.com/avatar=s800"},
			},
		},
		"contentDetails":   map[string]any{"relatedPlaylists": map[string]any{"uploads": uploadsID}},
		"brandingSettings": map[string]any{"image": map[string]any{"bannerExternalUrl": bannerImage}},
	}
}

func item(videoID, title, published, privacy string) map[string]any {
	return map[string]any{
		"snippet":        map[string]any{"title": title, "publishedAt": published},
		"contentDetails": map[string]any{"videoId": videoID, "videoPublishedAt": published},
		"status":         map[string]any{"privacyStatus": privacy},
	}
}

// playlistPage serves the uploads playlist over two pages, newest first as
// YouTube lists uploads, with a private and a deleted entry.
func playlistPage(id, token string) map[string]any {
	if id != uploadsID && id != playlistID {
		return map[string]any{"items": []any{}}
	}
	if token == "" {
		return map[string]any{
			"nextPageToken": "page2",
			"items": []any{
				item("newestvid01", "Newest", "2025-10-21T14:30:00Z", "public"),
				item("privatevid1", "Private video", "", "private"),
				item("lateday0102", "Second that day", "2024-01-02T20:00:00Z", "public"),
			},
		}
	}
	return map[string]any{"items": []any{
		item("0bNNs5GTru0", "Mario's Winter Run", "2024-01-02T13:00:01Z", "public"),
		item("deleted1234", "Deleted video", "2023-06-01T00:00:00Z", "public"),
		item("dec31video1", "New Year's Eve", "2023-12-31T09:00:00Z", "unlisted"),
	}}
}

func newTestProvider(t *testing.T) (*Provider, *fakeYouTube) {
	t.Helper()
	fake := &fakeYouTube{calls: map[string]int{}}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return New(youtube.NewClient(server.URL, testKey, server.Client()), time.UTC), fake
}

func TestSearchByFolderTagLooksTheChannelUp(t *testing.T) {
	p, fake := newTestProvider(t)
	hits, err := p.Search(context.Background(), "Brain Break Land [youtube-"+channelID+"]", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || hits[0].ID != channelID || hits[0].Title != "Brain Break Land" || hits[0].Year != 2021 {
		t.Fatalf("hits = %+v", hits)
	}
	if hits[1].ID != uploadsID || hits[1].Title != "Uploads from Brain Break Land" || len(hits[1].Aliases) != 0 {
		t.Errorf("second hit = %+v, want the uploads playlist without aliases", hits[1])
	}
	if len(hits[0].Aliases) != 1 || hits[0].Aliases[0] != "Brain Break Land [youtube-"+channelID+"]" {
		t.Errorf("aliases = %q, want the folder title", hits[0].Aliases)
	}
	if hits[0].ImageURL != "https://yt3.ggpht.com/avatar=s800" {
		t.Errorf("poster = %q, want the largest avatar", hits[0].ImageURL)
	}
	if fake.count("search") != 0 {
		t.Error("an ID in the folder name must avoid a search")
	}
}

func TestSearchByTitleKeepsYouTubesRanking(t *testing.T) {
	p, fake := newTestProvider(t)
	hits, err := p.Search(context.Background(), "Brain Break Land", nil)
	if err != nil {
		t.Fatal(err)
	}
	// The second search result no longer exists and is dropped.
	if len(hits) != 1 || hits[0].ID != channelID {
		t.Fatalf("hits = %+v", hits)
	}
	if fake.count("search") != 1 || fake.count("channels") != 1 {
		t.Errorf("calls = %v", fake.calls)
	}
}

func TestSearchByHandleAndStoredID(t *testing.T) {
	p, _ := newTestProvider(t)
	hits, err := p.Search(context.Background(), "https://www.youtube.com/@brainbreakland", nil)
	if err != nil || len(hits) != 2 || hits[0].ID != channelID {
		t.Fatalf("handle: hits = %+v, err = %v", hits, err)
	}
	hits, err = p.Search(context.Background(), "anything", map[string]string{ProviderKey: playlistID})
	if err != nil || len(hits) != 1 || hits[0].ID != playlistID || hits[0].Title != "Fitness Runs" {
		t.Fatalf("stored ID: hits = %+v, err = %v", hits, err)
	}
}

// Folder names as Silo hands them over: tags it does not know are kept, but
// "_" becomes a space.
func TestSearchFolderTagsAsSiloPassesThem(t *testing.T) {
	p, fake := newTestProvider(t)
	ctx := context.Background()

	hits, err := p.Search(ctx, "BrainBreakLand [UCA94TZluH5eQtkQpaCZQfRw]", nil)
	if err != nil || len(hits) != 2 || hits[0].ID != channelID {
		t.Fatalf("bare tag: hits = %+v, err = %v", hits, err)
	}
	// Silo compares the folder title with the result's titles: the folder
	// title itself must be among them, with and without its tag.
	if strings.Join(hits[0].Aliases, "|") != "BrainBreakLand [UCA94TZluH5eQtkQpaCZQfRw]|BrainBreakLand" {
		t.Errorf("aliases = %q", hits[0].Aliases)
	}

	hits, err = p.Search(ctx, "Matthew Wood [UC8WBLj aquoUjJkXPXMC5aA]", nil)
	if err != nil || len(hits) != 2 || hits[0].ID != underscoreChannelID || hits[1].ID != "UU8WBLj_aquoUjJkXPXMC5aA" {
		t.Fatalf("underscore tag: hits = %+v, err = %v", hits, err)
	}
	if strings.Join(hits[0].Aliases, "|") != "Matthew Wood [UC8WBLj aquoUjJkXPXMC5aA]|Matthew Wood" {
		t.Errorf("aliases = %q", hits[0].Aliases)
	}
	if fake.count("search") != 0 {
		t.Error("an ID in the folder name must avoid a search")
	}
	if fake.count("channels") != 2 {
		t.Errorf("channels calls = %d, want 2: the rebuilt candidates go in one lookup", fake.count("channels"))
	}
}

// A playlist folder ("BattleBots [PL...]") matches the playlist, carrying the
// folder title, with its owner's uploads as the weaker second candidate.
func TestSearchByPlaylistTag(t *testing.T) {
	p, fake := newTestProvider(t)
	ctx := context.Background()
	for _, query := range []string{
		"BattleBots [" + playlistID + "]",
		"BattleBots [PL22J3VaeABQD IZs7y60I3lUrrFTzkpat]",
	} {
		hits, err := p.Search(ctx, query, nil)
		if err != nil || len(hits) != 2 || hits[0].ID != playlistID || hits[1].ID != uploadsID {
			t.Fatalf("%q: hits = %+v, err = %v", query, hits, err)
		}
		if strings.Join(hits[0].Aliases, "|") != query+"|BattleBots" {
			t.Errorf("%q: aliases = %q", query, hits[0].Aliases)
		}
		if hits[1].Title != "Uploads from Brain Break Land" || len(hits[1].Aliases) != 0 {
			t.Errorf("%q: second hit = %+v", query, hits[1])
		}
	}
	if fake.count("search") != 0 || fake.count("channels") != 0 {
		t.Errorf("calls = %v, want playlist lookups only", fake.calls)
	}
}

// A folder named after the channel without its spaces still matches its
// title, but a channel search's other results get no alias.
func TestSearchByTitleRunTogether(t *testing.T) {
	p, _ := newTestProvider(t)
	hits, err := p.Search(context.Background(), "BrainBreakLand", nil)
	if err != nil || len(hits) != 1 || hits[0].ID != channelID {
		t.Fatalf("hits = %+v, err = %v", hits, err)
	}
	if len(hits[0].Aliases) != 1 || hits[0].Aliases[0] != "BrainBreakLand" {
		t.Errorf("aliases = %q", hits[0].Aliases)
	}
	hits, err = p.Search(context.Background(), "Brain Break Land", nil)
	if err != nil || len(hits) != 1 || len(hits[0].Aliases) != 0 {
		t.Fatalf("exact title: hits = %+v, err = %v", hits, err)
	}
}

// The uploads playlist offered beside a channel can be chosen and filled in.
func TestUploadsPlaylistSeries(t *testing.T) {
	p, fake := newTestProvider(t)
	detail, err := p.SeriesDetail(context.Background(), uploadsID)
	if err != nil || detail == nil {
		t.Fatalf("detail = %+v, err = %v", detail, err)
	}
	if detail.Title != "Uploads from Brain Break Land" || detail.PlaylistID != uploadsID || detail.PosterURL == "" || len(detail.Years) != 3 {
		t.Errorf("detail = %+v", detail.Series)
	}
	if fake.count("playlists") != 0 {
		t.Error("an uploads playlist is built from its channel, not looked up as a playlist")
	}
}

// Silo searches again on every scan of an unmatched folder. Even an empty
// answer is kept for an hour to save the daily search allowance.
func TestSearchByTitleIsAskedOnceAnHour(t *testing.T) {
	p, fake := newTestProvider(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return now }

	for range 3 {
		if hits, err := p.Search(ctx, "Brain Break Land", nil); err != nil || len(hits) != 1 {
			t.Fatalf("hits = %+v, err = %v", hits, err)
		}
	}
	// Same words, other case and extra spaces: the same question.
	if _, err := p.Search(ctx, "brain  break LAND", nil); err != nil {
		t.Fatal(err)
	}
	if fake.count("search") != 1 {
		t.Errorf("searches = %d, want 1", fake.count("search"))
	}
	// Nor are the channels it found looked up again, the one YouTube no
	// longer has among them: the folder's later scans cost nothing.
	if fake.count("channels") != 1 {
		t.Errorf("channel lookups = %d, want 1", fake.count("channels"))
	}

	fake.set(func() { fake.noSearchHits = true })
	for range 3 {
		if hits, err := p.Search(ctx, "Nobody Here", nil); err != nil || len(hits) != 0 {
			t.Fatalf("hits = %+v, err = %v", hits, err)
		}
	}
	if fake.count("search") != 2 {
		t.Errorf("searches = %d, want 2: an empty answer is kept as well", fake.count("search"))
	}

	now = now.Add(searchTTL + time.Second)
	if _, err := p.Search(ctx, "Nobody Here", nil); err != nil {
		t.Fatal(err)
	}
	if fake.count("search") != 3 {
		t.Errorf("searches = %d, want 3: an hour later it is asked again", fake.count("search"))
	}
}

// An in-memory transport lets synctest wait until all callers have joined
// the cold search before releasing its answer.
type searchTransport struct {
	release chan struct{}
	calls   int
	mu      sync.Mutex
}

func (s *searchTransport) RoundTrip(*http.Request) (*http.Response, error) {
	s.mu.Lock()
	s.calls++
	s.mu.Unlock()
	<-s.release
	w := httptest.NewRecorder()
	_, _ = w.WriteString(`{"items":[]}`)
	return w.Result(), nil
}

func TestConcurrentSearchSharesOneRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		transport := &searchTransport{release: make(chan struct{})}
		client := youtube.NewClient("", testKey, &http.Client{Transport: transport})
		p := New(client, time.UTC)
		for i := range 8 {
			go func() {
				query := []string{"Same channel", "same  CHANNEL"}[i%2]
				if _, err := p.Search(t.Context(), query, nil); err != nil {
					t.Error(err)
				}
			}()
		}
		synctest.Wait()
		close(transport.release)
		synctest.Wait()
		if transport.calls != 1 {
			t.Errorf("eight overlapping searches made %d calls", transport.calls)
		}
	})
}

func TestSearchFailureIsNotKept(t *testing.T) {
	p, fake := newTestProvider(t)
	ctx := context.Background()
	fake.set(func() { fake.quota = true })
	if _, err := p.Search(ctx, "Brain Break Land", nil); err == nil {
		t.Fatal("want the quota error")
	}
	fake.set(func() { fake.quota = false })
	if hits, err := p.Search(ctx, "Brain Break Land", nil); err != nil || len(hits) != 1 {
		t.Fatalf("after the quota came back: hits = %+v, err = %v", hits, err)
	}
}

func TestCachesAreBounded(t *testing.T) {
	m := map[string]cached[int]{}
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	put(m, "old", 1, now, now.Add(-time.Minute), 3) // already expired
	put(m, "a", 1, now, now.Add(time.Hour), 3)
	put(m, "b", 1, now, now.Add(time.Hour), 3)
	put(m, "c", 1, now, now.Add(time.Hour), 3) // full: the expired entry makes room
	if _, ok := m["old"]; ok || len(m) != 3 {
		t.Fatalf("after dropping the expired entry: %v", m)
	}
	put(m, "a", 2, now, now.Add(time.Hour), 3) // replacing needs no room
	if len(m) != 3 || m["a"].value != 2 {
		t.Fatalf("after replacing: %v", m)
	}
	put(m, "d", 1, now, now.Add(time.Hour), 3) // full, nothing expired: start again
	if len(m) != 1 || m["d"].value != 1 {
		t.Fatalf("after starting again: %v", m)
	}
}

func TestSearchUnknownChannelFindsNothing(t *testing.T) {
	p, _ := newTestProvider(t)
	hits, err := p.Search(context.Background(), "Gone [UCgone000000000000000000]", nil)
	if err != nil || len(hits) != 0 {
		t.Fatalf("hits = %+v, err = %v", hits, err)
	}
}

func TestSeriesDetailSeasonsAndEpisodes(t *testing.T) {
	p, fake := newTestProvider(t)
	ctx := context.Background()

	detail, err := p.SeriesDetail(ctx, channelID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.FirstAirDate != "2023-06-01" || detail.LastAirDate != "2025-10-21" {
		t.Errorf("air dates = %s..%s", detail.FirstAirDate, detail.LastAirDate)
	}
	if got := detail.Years; len(got) != 3 || got[0] != 2023 || got[2] != 2025 {
		t.Errorf("years = %v", got)
	}
	if !strings.HasPrefix(detail.BannerURL, bannerImage+"=w2560") {
		t.Errorf("banner = %q, want the full-size banner", detail.BannerURL)
	}
	if detail.Overview != "Fitness runs for kids." {
		t.Errorf("overview = %q", detail.Overview)
	}

	seasons, err := p.Seasons(ctx, channelID)
	if err != nil {
		t.Fatal(err)
	}
	if len(seasons) != 3 || seasons[1].Number != 2024 || seasons[1].Count != 2 || seasons[1].AirDate != "2024-01-02" {
		t.Errorf("seasons = %+v", seasons)
	}

	episodes, err := p.Episodes(ctx, channelID, 2024)
	if err != nil {
		t.Fatal(err)
	}
	if len(episodes) != 2 {
		t.Fatalf("episodes = %+v", episodes)
	}
	first := episodes[0]
	if first.VideoID != "0bNNs5GTru0" || first.Number != 10201 || first.AirDate != "2024-01-02" ||
		first.Title != "Full title of 0bNNs5GTru0" || first.Overview != "About 0bNNs5GTru0" ||
		first.RuntimeMinutes != 6 || first.StillURL != "https://i.ytimg.com/vi/0bNNs5GTru0/maxresdefault.jpg" {
		t.Errorf("first episode = %+v", first)
	}
	if episodes[1].VideoID != "lateday0102" || episodes[1].Number != 10202 {
		t.Errorf("second episode = %+v", episodes[1])
	}

	// A video that no longer has details keeps its listing title.
	old, err := p.Episodes(ctx, channelID, 2023)
	if err != nil {
		t.Fatal(err)
	}
	if len(old) != 2 || old[0].VideoID != "deleted1234" || old[0].Title != "Deleted video" || old[0].Overview != "" {
		t.Errorf("2023 = %+v", old)
	}

	// One refresh lists the channel once, however many seasons it asks for.
	if n := fake.count("playlistItems"); n != 2 {
		t.Errorf("playlistItems calls = %d, want 2 (one listing of two pages)", n)
	}
	if n := fake.count("channels"); n != 1 {
		t.Errorf("channels calls = %d, want 1", n)
	}
	before := fake.count("videos")
	if _, err := p.Episodes(ctx, channelID, 2024); err != nil {
		t.Fatal(err)
	}
	if fake.count("videos") != before {
		t.Error("video details were fetched again inside their cache lifetime")
	}
}

// After an hour a listing is checked by its first page, one call. It is
// listed whole again when that page shows a change, and once a day whatever
// the page shows.
func TestListingIsCheckedByItsFirstPage(t *testing.T) {
	p, fake := newTestProvider(t)
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return now }
	ctx := context.Background()
	calls := func() int { return fake.count("playlistItems") }
	seasons := func() []Season {
		t.Helper()
		seasons, err := p.Seasons(ctx, channelID)
		if err != nil {
			t.Fatal(err)
		}
		return seasons
	}

	seasons()
	if calls() != 2 {
		t.Fatalf("first listing: %d calls, want 2 (both pages)", calls())
	}
	seasons()
	if calls() != 2 {
		t.Errorf("inside the hour: %d calls, want none more", calls())
	}
	for range 3 {
		now = now.Add(listingTTL + time.Minute)
		seasons()
	}
	if calls() != 5 {
		t.Errorf("three checks, nothing new: %d calls, want 5 (one page each)", calls())
	}

	fake.set(func() { fake.newUpload = true })
	now = now.Add(listingTTL + time.Minute)
	if got := seasons(); calls() != 7 || got[len(got)-1].Number != 2025 || got[len(got)-1].Count != 2 {
		t.Errorf("a new upload: %d calls, seasons %+v; want 7 calls and two uploads in 2025", calls(), got)
	}

	now = now.Add(listingMaxAge + time.Minute)
	seasons()
	if calls() != 9 {
		t.Errorf("a day later: %d calls, want 9 (listed whole whatever its first page says)", calls())
	}
}

func TestFirstPageUpdatesWithTheSameID(t *testing.T) {
	p, fake := newTestProvider(t)
	now := time.Now()
	p.now = func() time.Time { return now }
	series := &Series{ID: playlistID, PlaylistID: playlistID, Kind: youtube.RefPlaylist}
	const id = "newestvid01"
	refresh := func(title, date, privacy string) []NumberedUpload {
		t.Helper()
		fake.set(func() {
			fake.page = func(string) map[string]any {
				return map[string]any{
					"pageInfo": map[string]int{"totalResults": 1},
					"items":    []any{item(id, title, date, privacy)},
				}
			}
		})
		now = now.Add(listingTTL)
		got, err := p.Listing(t.Context(), series)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	const published = "2024-01-01T12:00:00Z"
	if got := refresh("First", published, "private"); len(got) != 0 {
		t.Fatalf("private = %+v", got)
	}
	if got := refresh("First", published, "public"); len(got) != 1 {
		t.Fatalf("became public = %+v", got)
	}
	if _, found, err := p.Video(t.Context(), id); err != nil || !found {
		t.Fatalf("caching details: found = %v, err = %v", found, err)
	}
	if got := refresh("Edited", published, "public"); len(got) != 1 || got[0].Title != "Edited" {
		t.Errorf("new title = %+v", got)
	}
	if _, ok := p.videos[id]; ok {
		t.Error("old video details would override the new title")
	}
	if got := refresh("Edited", "2023-12-31T12:00:00Z", "public"); len(got) != 1 || got[0].Season != 2023 {
		t.Errorf("new date = %+v", got)
	}
	if got := refresh("Edited", "", "public"); len(got) != 0 {
		t.Errorf("removed date = %+v", got)
	}
}

func TestMissingPlaylistDoesNotReplaceCachedListing(t *testing.T) {
	p, fake := newTestProvider(t)
	now := time.Now()
	p.now = func() time.Time { return now }
	if got, err := p.Seasons(t.Context(), playlistID); err != nil || len(got) != 3 {
		t.Fatalf("original seasons = %+v, err = %v", got, err)
	}
	fake.set(func() { fake.page = func(string) map[string]any { return nil } })
	now = now.Add(listingTTL + time.Second)
	_, err := p.Seasons(t.Context(), playlistID)
	var apiErr *youtube.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 404 || len(p.listings[playlistID].value.uploads) != 5 {
		t.Errorf("missing playlist: err = %v, cached uploads = %d", err, len(p.listings[playlistID].value.uploads))
	}
	for _, id := range []string{channelID, uploadsID} {
		if got, err := p.Seasons(t.Context(), id); err != nil || len(got) != 0 {
			t.Errorf("empty channel %s: seasons = %+v, err = %v", id, got, err)
		}
	}
	fake.set(func() { fake.page = nil })
	if got, err := p.Seasons(t.Context(), playlistID); err != nil || len(got) != 3 {
		t.Errorf("immediate retry = %+v, err = %v", got, err)
	}
	now = now.Add(listingTTL)
	if got, err := p.Seasons(t.Context(), channelID); err != nil || len(got) != 3 {
		t.Fatalf("channel with uploads = %+v, err = %v", got, err)
	}
	fake.set(func() { fake.page = func(string) map[string]any { return nil } })
	now = now.Add(listingTTL)
	if _, err := p.Seasons(t.Context(), channelID); !errors.As(err, &apiErr) || apiErr.Status != 404 {
		t.Errorf("previously populated uploads playlist: err = %v, want 404", err)
	}
}

// A playlist whose size YouTube does not give cannot be checked by its first
// page: it is listed whole each time.
func TestListingWithoutASizeIsListedWhole(t *testing.T) {
	p, fake := newTestProvider(t)
	fake.set(func() { fake.noTotals = true })
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return now }
	ctx := context.Background()
	for range 2 {
		if _, err := p.Seasons(ctx, channelID); err != nil {
			t.Fatal(err)
		}
		now = now.Add(listingTTL + time.Minute)
	}
	if n := fake.count("playlistItems"); n != 4 {
		t.Errorf("playlistItems calls = %d, want 4", n)
	}
}

func TestPlaylistSeries(t *testing.T) {
	p, _ := newTestProvider(t)
	detail, err := p.SeriesDetail(context.Background(), playlistID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Kind != youtube.RefPlaylist || detail.ChannelName != "Brain Break Land" || detail.PlaylistID != playlistID {
		t.Errorf("detail = %+v", detail.Series)
	}
}

func TestQuotaExceededIsReportedNotRetried(t *testing.T) {
	p, fake := newTestProvider(t)
	fake.set(func() { fake.quota = true })
	_, err := p.Search(context.Background(), "Brain Break Land", nil)
	var apiErr *youtube.APIError
	if !errors.As(err, &apiErr) || !apiErr.QuotaExceeded() {
		t.Fatalf("err = %v, want a quota error", err)
	}
	if fake.count("search") != 1 {
		t.Errorf("search calls = %d: a spent quota must not be retried", fake.count("search"))
	}
	if strings.Contains(err.Error(), testKey) {
		t.Error("the error message contains the API key")
	}
}

func TestNoAPIKey(t *testing.T) {
	p := New(youtube.NewClient("http://127.0.0.1:1", "", nil), nil)
	if _, err := p.Search(context.Background(), "Brain Break Land", nil); !errors.Is(err, youtube.ErrNoAPIKey) {
		t.Fatalf("err = %v, want ErrNoAPIKey", err)
	}
}

func TestSingleSeasonMode(t *testing.T) {
	fake := &fakeYouTube{calls: map[string]int{}}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	p := New(youtube.NewClient(server.URL, testKey, server.Client()), time.UTC, WithSeasonMode(SingleSeason))
	ctx := context.Background()

	seasons, err := p.Seasons(ctx, channelID)
	if err != nil || len(seasons) != 1 || seasons[0].Number != 1 || seasons[0].Count != 5 || seasons[0].AirDate != "2023-06-01" {
		t.Fatalf("seasons = %+v, err = %v", seasons, err)
	}
	episodes, err := p.Episodes(ctx, channelID, 1)
	if err != nil || len(episodes) != 5 {
		t.Fatalf("episodes = %+v, err = %v", episodes, err)
	}
	if episodes[2].VideoID != "0bNNs5GTru0" || episodes[2].Number != 2024010201 || episodes[2].AirDate != "2024-01-02" {
		t.Errorf("episode = %+v", episodes[2])
	}
	detail, err := p.SeriesDetail(ctx, channelID)
	if err != nil || detail.Seasons != 1 || len(detail.Years) != 3 || detail.Years[0] != 2023 {
		t.Errorf("detail seasons = %d, years = %v, err = %v", detail.Seasons, detail.Years, err)
	}
}

// The two January 2nd uploads straddle a page boundary. The playlist lists
// the later upload first. Changing the requested order must preserve that
// position even when the cached listing is chronological.
func TestPinchflatChannelAndPlaylistOrders(t *testing.T) {
	p, fake := newTestProvider(t)
	ctx := context.Background()
	for _, tc := range []struct {
		id                    string
		first, second         string
		number, defaultNumber int
	}{
		{channelID, "0bNNs5GTru0", "lateday0102", 10298, 10201},
		{uploadsID, "0bNNs5GTru0", "lateday0102", 10298, 10201},
		{playlistID, "lateday0102", "0bNNs5GTru0", 10200, 10202},
	} {
		t.Run(tc.id, func(t *testing.T) {
			before := fake.count("playlistItems")
			episodes, err := p.EpisodesIn(ctx, tc.id, 2024, Pinchflat)
			if err != nil || len(episodes) != 2 {
				t.Fatalf("episodes = %+v, err = %v", episodes, err)
			}
			first, second := episodes[0], episodes[1]
			if first.VideoID != tc.first || first.Number != tc.number || first.Default == nil ||
				first.Default.Number != tc.defaultNumber || second.VideoID != tc.second || second.Number != tc.number+1 {
				t.Errorf("Pinchflat episodes = %+v", episodes)
			}
			normal, err := p.Episodes(ctx, tc.id, 2024)
			if err != nil || len(normal) != 2 || normal[0].VideoID != "0bNNs5GTru0" || normal[0].Number != 10201 || normal[0].Default != nil {
				t.Errorf("configured order after Pinchflat = %+v, err = %v", normal, err)
			}
			if calls := fake.count("playlistItems") - before; calls != 2 {
				t.Errorf("playlistItems calls = %d, want one two-page listing", calls)
			}
		})
	}
}

func TestPinchflatPlaylistBackdropUsesNewestUpload(t *testing.T) {
	p, _ := newTestProvider(t)
	p.mode, p.backdrop = Pinchflat, VideoBackdrop
	series := &Series{ID: playlistID}
	numbered := Number([]Upload{
		{VideoID: "latenight01", Published: at("2024-01-02T22:00:00Z"), PlaylistPosition: 1},
		{VideoID: "morning0123", Published: at("2024-01-02T08:00:00Z"), PlaylistPosition: 2},
	}, time.UTC, Pinchflat)
	p.listings[playlistID] = cached[listing]{value: listing{uploads: numbered}, expires: p.now().Add(time.Hour)}
	got, err := p.Backdrop(context.Background(), series)
	if err != nil || got != "https://i.ytimg.com/vi/latenight01/maxresdefault.jpg" {
		t.Errorf("backdrop = %q, err = %v", got, err)
	}
}

func TestBackdropChoices(t *testing.T) {
	cases := map[Backdrop]string{
		NoBackdrop:     "",
		BannerBackdrop: bannerImage + "=w2560",
		VideoBackdrop:  "https://i.ytimg.com/vi/newestvid01/maxresdefault.jpg",
	}
	for choice, want := range cases {
		fake := &fakeYouTube{calls: map[string]int{}}
		server := httptest.NewServer(fake)
		p := New(youtube.NewClient(server.URL, testKey, server.Client()), time.UTC, WithBackdrop(choice))
		detail, err := p.SeriesDetail(context.Background(), channelID)
		server.Close()
		if err != nil || detail.BackdropURL != want {
			t.Errorf("%s: backdrop = %q, want %q (err %v)", choice, detail.BackdropURL, want, err)
		}
	}
	if ParseBackdrop("") != NoBackdrop || ParseBackdrop("banner") != BannerBackdrop || ParseBackdrop("video") != VideoBackdrop || ParseBackdrop("x") != NoBackdrop {
		t.Error("ParseBackdrop")
	}
}

// shortCall is a context that gives up the way Silo's 30-second call
// deadline does, but at once.
func shortCall(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	t.Cleanup(cancel)
	return ctx
}

// A channel too large to list within Silo's deadline is listed in the
// background: the call that ran out of time says so, the listing goes on, and
// the next call gets it without listing the channel again.
func TestSlowListingFinishesInTheBackground(t *testing.T) {
	p, fake := newTestProvider(t)
	p.work.margin = 0
	release := fake.holdListings(t)

	if _, err := p.Seasons(shortCall(t), channelID); !errors.Is(err, ErrStillWorking) {
		t.Fatalf("err = %v, want ErrStillWorking", err)
	}
	release()
	seasons, err := p.Seasons(context.Background(), channelID)
	if err != nil || len(seasons) != 3 {
		t.Fatalf("seasons = %+v, err = %v", seasons, err)
	}
	if got := fake.count("playlistItems"); got != 2 {
		t.Errorf("playlistItems calls = %d, want 2: the two pages, listed once", got)
	}
}

// Thousands of videos' details take longer than Silo waits too. The episodes
// then come back with the listing's titles and dates, enough to link the
// files, and the details fetched meanwhile fill in the next answer.
func TestSlowVideoDetailsLeaveTheListingsTitles(t *testing.T) {
	p, fake := newTestProvider(t)
	p.work.margin = 0
	warned := warnings(p)
	if _, err := p.Seasons(context.Background(), channelID); err != nil {
		t.Fatal(err)
	}
	release := fake.holdListings(t)

	episodes, err := p.Episodes(shortCall(t), channelID, 2024)
	if err != nil || len(episodes) != 2 {
		t.Fatalf("episodes = %+v, err = %v", episodes, err)
	}
	// The answer is a success to Silo; the warning says what it lacks.
	if len(*warned) != 1 || !strings.Contains((*warned)[0], "went back without") {
		t.Errorf("warnings = %q, want one that episodes went back without their details", *warned)
	}
	if episodes[0].Title != "Mario's Winter Run" || episodes[0].AirDate != "2024-01-02" || episodes[0].RuntimeMinutes != 0 {
		t.Errorf("episode before its details = %+v, want the listing's title and date", episodes[0])
	}
	release()
	episodes, err = p.Episodes(context.Background(), channelID, 2024)
	if err != nil || len(episodes) != 2 || episodes[0].Title != "Full title of 0bNNs5GTru0" || episodes[0].RuntimeMinutes != 6 {
		t.Fatalf("episodes after the details = %+v, err = %v", episodes, err)
	}
	if got := fake.count("videos"); got != 1 {
		t.Errorf("videos calls = %d, want 1: the details fetched once", got)
	}
	if len(*warned) != 1 {
		t.Errorf("warnings = %q, want none for the complete answer", *warned)
	}
}

// The details of a channel's videos are fetched a few calls at a time, and a
// failure stops the fetch with what the finished calls brought.
func TestVideoDetailsAreFetchedAFewCallsAtATime(t *testing.T) {
	p, fake := newTestProvider(t)
	ids := make([]string, 0, 230)
	for i := range 230 {
		ids = append(ids, fmt.Sprintf("vid%08d", i))
	}
	videos, err := p.fetchVideos(context.Background(), ids)
	if err != nil || len(videos) != len(ids) {
		t.Fatalf("%d videos, err = %v; want %d", len(videos), err, len(ids))
	}
	if fake.count("videos") != 5 {
		t.Errorf("%d calls, want 5: 50 videos to a call", fake.count("videos"))
	}
	if cached, missing := p.cachedVideos(ids); len(cached) != len(ids) || len(missing) != 0 {
		t.Errorf("%d kept, %d missing", len(cached), len(missing))
	}

	fake.set(func() { fake.quota = true })
	if _, err := p.fetchVideos(context.Background(), []string{"another0001"}); err == nil {
		t.Error("want the quota error")
	}
	called := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	go func() {
		defer close(called)
		if _, err := p.fetchVideos(ctx, ids); err == nil {
			t.Error("a fetch that was called off: want its error")
		}
	}()
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("a fetch that was called off did not return")
	}
}

// warnings collects what a provider warns of.
func warnings(p *Provider) *[]string {
	var mu sync.Mutex
	got := &[]string{}
	p.warn = func(msg string, keyvals ...any) {
		mu.Lock()
		defer mu.Unlock()
		*got = append(*got, msg+" "+fmt.Sprint(keyvals...))
	}
	return got
}

// A playlist longer than the listing's limit is listed as far as the limit,
// and says so: the files of the videos past it link to no episode, and
// nothing else would show why.
func TestListingCutShortIsWarnedOf(t *testing.T) {
	p, fake := newTestProvider(t)
	got := warnings(p)
	p.maxPages = 1
	series, err := p.SeriesByID(context.Background(), channelID)
	if err != nil {
		t.Fatal(err)
	}
	listing, err := p.Listing(context.Background(), series)
	if err != nil || len(listing) != 2 || fake.count("playlistItems") != 1 {
		t.Fatalf("listing = %d uploads in %d calls, err = %v; want the first page's 2", len(listing), fake.count("playlistItems"), err)
	}
	if len(*got) != 1 || !strings.Contains((*got)[0], "cut short") || !strings.Contains((*got)[0], uploadsID) {
		t.Errorf("warnings = %q, want one that the listing was cut short", *got)
	}
}

func TestShorten(t *testing.T) {
	long := "Mario runs through the snow.\n\nSubscribe: https://example.com/subscribe\n#fitness #kids #running"
	for name, c := range map[string]struct {
		text  string
		limit int
		want  string
	}{
		"no limit":              {long, 0, long},
		"short enough":          {"A short one.", 500, "A short one."},
		"exactly the limit":     {"12345", 5, "12345"},
		"at a paragraph":        {long, 60, "Mario runs through the snow."},
		"at a line":             {"First line of it\nsecond line, which is rather longer than the first", 30, "First line of it"},
		"at a sentence":         {"One sentence here. Another sentence that goes on and on and on.", 40, "One sentence here."},
		"at a word":             {"words words words words words words words", 22, "words words words…"},
		"one long word":         {"Supercalifragilisticexpialidocious", 10, "Supercalif…"},
		"characters, not bytes": {"äöüäöüäöüäöü", 5, "äöüäö…"},
		"a break too early":     {"Hi.\n\nThen a long paragraph without any stop in it at all to speak of", 40, "Hi.\n\nThen a long paragraph without any…"},
	} {
		if got := shorten(c.text, c.limit); got != c.want {
			t.Errorf("%s: shorten(%d) = %q, want %q", name, c.limit, got, c.want)
		}
	}
}

// An episode carries as much of its video's description as the provider is
// told to; a movie and a series keep all of theirs.
func TestEpisodeOverviewLimit(t *testing.T) {
	p, _ := newTestProvider(t)
	p.overviewLimit = 9
	episodes, err := p.Episodes(context.Background(), channelID, 2024)
	if err != nil || len(episodes) != 2 {
		t.Fatalf("episodes = %+v, err = %v", episodes, err)
	}
	if episodes[0].Overview != "About…" {
		t.Errorf("overview = %q, want it cut at a word", episodes[0].Overview)
	}
	movie, err := p.Movie(context.Background(), "0bNNs5GTru0")
	if err != nil || movie.Overview != "About 0bNNs5GTru0" {
		t.Errorf("movie = %+v, err = %v; want the whole description", movie, err)
	}
}

// A video whose maxres thumbnail YouTube answers 404 for gets its next size
// as its still, and one with no thumbnail left gets none; each is checked once
// while its details are cached.
func TestMissingThumbnailsStepDown(t *testing.T) {
	fake := &fakeYouTube{calls: map[string]int{}}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	var mu sync.Mutex
	checked := map[string]int{}
	check := func(_ context.Context, url string) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		checked[url]++
		return !strings.Contains(url, "/lateday0102/") && url != "https://i.ytimg.com/vi/0bNNs5GTru0/maxresdefault.jpg", nil
	}
	p := New(youtube.NewClient(server.URL, testKey, server.Client()), time.UTC, WithThumbnailCheck(check))
	ctx := context.Background()
	for range 2 {
		episodes, err := p.Episodes(ctx, channelID, 2024)
		if err != nil || len(episodes) != 2 {
			t.Fatalf("episodes = %+v, err = %v", episodes, err)
		}
		if got := episodes[0].StillURL; got != "https://i.ytimg.com/vi/0bNNs5GTru0/hqdefault.jpg" {
			t.Errorf("still = %q, want hqdefault", got)
		}
		if got := episodes[1].StillURL; got != "" {
			t.Errorf("still with no thumbnail there = %q, want none", got)
		}
	}
	if checked["https://i.ytimg.com/vi/0bNNs5GTru0/maxresdefault.jpg"] != 1 || checked["https://i.ytimg.com/vi/0bNNs5GTru0/hqdefault.jpg"] != 1 {
		t.Errorf("checks = %v, want each size once", checked)
	}
	movie, err := p.Movie(ctx, "0bNNs5GTru0")
	if err != nil || movie.Thumbnail.URL != "https://i.ytimg.com/vi/0bNNs5GTru0/hqdefault.jpg" {
		t.Errorf("movie thumbnail = %+v, err = %v", movie, err)
	}
}
