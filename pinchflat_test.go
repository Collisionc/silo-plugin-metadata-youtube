package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

func TestPinchflatIndividualEpisode(t *testing.T) {
	fakeAPI(t)
	stem := filepath.Join(t.TempDir(), "s2024e010299 - New title")
	if err := os.WriteFile(stem+".mp4", nil, 0644); err != nil {
		t.Fatal(err)
	}
	sidecar := `<episodedetails><uniqueid type="youtube">0bNNs5GTru0</uniqueid><season>2024</season><episode>010299</episode></episodedetails>`
	if err := os.WriteFile(stem+".nfo", []byte(sidecar), 0644); err != nil {
		t.Fatal(err)
	}
	req := &pluginv1.GetMetadataRequest{ItemType: "episode", FilePath: stem + ".mp4"}
	plain := configuredWith(t, map[string]any{"api_key": "k"})
	if meta, err := plain.GetMetadata(t.Context(), req); err != nil || meta.GetItem() != nil {
		t.Fatalf("non-Pinchflat lookup = %+v, %v", meta, err)
	}
	s := configuredWith(t, map[string]any{"api_key": "k", "seasons": "pinchflat"})
	if meta, err := s.GetMetadata(t.Context(), req); err != nil || meta.GetItem().GetProviderId() != "0bNNs5GTru0" {
		t.Fatalf("episode lookup = %+v, %v", meta, err)
	}
}

// Silo sends only one file with the series, then asks for the years separately.
// Deliberately put the two March 13 videos in the opposite order on YouTube.
func TestPinchflatSeriesRefresh(t *testing.T) {
	const channel = "UCA94TZluH5eQtkQpaCZQfRw"
	videos := []struct {
		id, published, title string
		year, episode        int
	}{
		{"trailer0001", "2007-02-23T12:00:00Z", "Water-Proof Trailer", 2007, 22399},
		{"darkness001", "2007-04-18T12:00:00Z", "300 - Army Of Darkness", 2007, 41899},
		{"blade000001", "2010-04-16T12:00:00Z", "Miracle Blade Test", 2010, 41699},
		{"burger00001", "2016-02-10T12:00:00Z", "Binging with Babish: Parks & Rec Burger Cookoff", 2016, 21099},
		{"timpano0001", "2016-02-20T12:00:00Z", "Binging with Babish: Il Timpano from Big Night", 2016, 22099},
		{"reddit00001", "2016-03-13T20:00:00Z", "Reddit AMA: What's Your Favorite Healthy 5-Minute Snack?", 2016, 31398},
		{"croque00001", "2016-03-13T10:00:00Z", "Croque Madame: The Ultimate Breakfast Sandwich", 2016, 31399},
	}
	root := t.TempDir()
	var representative string
	var items []any
	want := make(map[string]string)
	for _, v := range videos {
		dir := filepath.Join(root, fmt.Sprintf("Season %d", v.year))
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		title := strings.NewReplacer(":", "：", "?", "？").Replace(v.title)
		number := fmt.Sprintf("s%de%06d", v.year, v.episode)
		path := filepath.Join(dir, number+" - "+title+".mp4")
		if err := os.WriteFile(path, nil, 0644); err != nil {
			t.Fatal(err)
		}
		if representative == "" {
			representative = path
		}
		want[number] = v.id
		items = append(items, map[string]any{
			"snippet":        map[string]string{"title": v.title},
			"contentDetails": map[string]string{"videoId": v.id, "videoPublishedAt": v.published},
		})
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/channels":
			_, _ = fmt.Fprintf(w, `{"items":[{"id":%q,"snippet":{"title":"Babish Culinary Universe"},"contentDetails":{"relatedPlaylists":{"uploads":"UUA94TZluH5eQtkQpaCZQfRw"}}}]}`, channel)
		case "/playlistItems":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		case "/videos":
			_, _ = w.Write([]byte(`{"items":[]}`)) // the listing alone must suffice
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	previous := youtubeBaseURL
	youtubeBaseURL = api.URL
	defer func() { youtubeBaseURL = previous }()
	connectHost(t)
	s := configuredWith(t, map[string]any{"api_key": "k", "seasons": "pinchflat"})
	meta, err := s.GetMetadata(t.Context(), &pluginv1.GetMetadataRequest{
		ItemType: "series", ProviderId: channel, FilePath: representative,
	})
	if err != nil || meta.GetItem().GetSeasonCount() != 3 {
		t.Fatalf("series = %v, err = %v", meta, err)
	}
	for _, year := range []int32{2016, 2007, 2010} {
		episodes, err := s.GetEpisodes(t.Context(), &pluginv1.GetEpisodesRequest{
			ProviderIds: meta.Item.ProviderIds, SeasonNumber: year,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, ep := range episodes.Episodes {
			key := fmt.Sprintf("s%de%06d", ep.SeasonNumber, ep.EpisodeNumber)
			if id := want[key]; id == "" || ep.ProviderId != id || ownID(ep.ProviderIds) != id {
				t.Errorf("%s = %s, want %s", key, ep.ProviderId, id)
			}
			delete(want, key)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing episodes: %v", want)
	}
}

// slowAPI is a YouTube with one channel, whose listing can be held back.
type slowAPI struct {
	mu   sync.Mutex
	gate chan struct{}
}

func (a *slowAPI) hold() (release func()) {
	gate := make(chan struct{})
	a.mu.Lock()
	defer a.mu.Unlock()
	a.gate = gate
	return sync.OnceFunc(func() { close(gate) })
}

func newSlowAPI(t *testing.T) *slowAPI {
	t.Helper()
	a := &slowAPI{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/channels":
			_, _ = w.Write([]byte(`{"items":[{"id":"UCA94TZluH5eQtkQpaCZQfRw","snippet":{"title":"Babish"},"contentDetails":{"relatedPlaylists":{"uploads":"UUA94TZluH5eQtkQpaCZQfRw"}}}]}`))
		case "/playlistItems":
			a.mu.Lock()
			gate := a.gate
			a.mu.Unlock()
			if gate != nil {
				<-gate
			}
			_, _ = w.Write([]byte(`{"items":[
				{"snippet":{"title":"Reddit AMA"},"contentDetails":{"videoId":"reddit00001","videoPublishedAt":"2016-03-13T20:00:00Z"}},
				{"snippet":{"title":"Croque Madame"},"contentDetails":{"videoId":"croque00001","videoPublishedAt":"2016-03-13T10:00:00Z"}}]}`))
		default:
			_, _ = w.Write([]byte(`{"items":[]}`))
		}
	}))
	t.Cleanup(server.Close)
	previous := youtubeBaseURL
	youtubeBaseURL = server.URL
	t.Cleanup(func() { youtubeBaseURL = previous })
	return a
}
