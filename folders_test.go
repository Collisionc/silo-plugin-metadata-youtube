package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtimehost"
)

// fakeHost keeps instance state as Silo does: a version per key, and a write
// that expected another version is refused.
type fakeHost struct {
	pluginv1.UnimplementedRuntimeHostServer
	mu       sync.Mutex
	values   map[string][]byte
	versions map[string]int64
	writes   int
	down     bool
}

func (h *fakeHost) ReadInstanceState(_ context.Context, req *pluginv1.ReadInstanceStateRequest) (*pluginv1.ReadInstanceStateResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.down {
		return nil, status.Error(codes.Unavailable, "down")
	}
	value, found := h.values[req.GetKey()]
	return &pluginv1.ReadInstanceStateResponse{Value: value, Found: found, Version: h.versions[req.GetKey()], Versioned: true}, nil
}

func (h *fakeHost) WriteInstanceState(_ context.Context, req *pluginv1.WriteInstanceStateRequest) (*pluginv1.WriteInstanceStateResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.down {
		return nil, status.Error(codes.Unavailable, "down")
	}
	key := req.GetKey()
	if req.ExpectedVersion != nil && req.GetExpectedVersion() != h.versions[key] {
		return nil, status.Error(codes.Aborted, "changed")
	}
	h.writes++
	h.values[key] = bytes.Clone(req.GetValue())
	h.versions[key]++
	return &pluginv1.WriteInstanceStateResponse{Version: h.versions[key]}, nil
}

func (h *fakeHost) set(change func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	change()
}

// connectHost gives the plugin a Silo to keep its state in, over gRPC.
func connectHost(t *testing.T) *fakeHost {
	t.Helper()
	host := &fakeHost{values: make(map[string][]byte), versions: make(map[string]int64)}
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	pluginv1.RegisterRuntimeHostServer(server, host)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///silo", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client, previous := runtimehost.NewClient(conn), hostState
	hostState = func() instanceState { return client }
	t.Cleanup(func() { hostState = previous })
	return host
}

func TestFolderStore(t *testing.T) {
	host := connectHost(t)
	ctx := t.Context()
	add := func(folder string) func([]string) []string {
		return func(kept []string) []string {
			if slices.Contains(kept, folder) {
				return kept
			}
			return append(slices.Clone(kept), folder)
		}
	}
	var store folderStore
	if got, err := store.Folders(ctx, "UC1"); err != nil || len(got) != 0 {
		t.Fatalf("empty store: %q, %v", got, err)
	}
	// Refreshes of many series store side by side, several under one key.
	var all sync.WaitGroup
	ids := make([]string, 200)
	for i := range ids {
		ids[i] = "UC" + strings.Repeat("a", i)
	}
	for i := 0; i < len(ids); i += 4 {
		for _, id := range ids[i : i+4] {
			all.Go(func() {
				if err := store.UpdateFolders(ctx, id, add("/media/"+id)); err != nil {
					t.Errorf("%s: %v", id, err)
				}
			})
		}
		all.Wait()
	}
	for _, id := range ids {
		if got, err := store.Folders(ctx, id); err != nil || !slices.Equal(got, []string{"/media/" + id}) {
			t.Errorf("%s: %q, %v", id, got, err)
		}
	}
	if len(host.values) > folderKeys {
		t.Errorf("%d keys in use; Silo allows 256", len(host.values))
	}
	writes := host.writes
	if err := store.UpdateFolders(ctx, ids[5], add("/media/"+ids[5])); err != nil || host.writes != writes {
		t.Errorf("an unchanged folder was written again (%d writes), err = %v", host.writes-writes, err)
	}

	for _, stored := range []string{"not JSON", "null", `{"UC1":7}`} {
		host.set(func() { host.values[folderKey("UC1")] = []byte(stored) })
		if got, err := store.Folders(ctx, "UC1"); (err == nil) != (stored == "null") || len(got) != 0 {
			t.Errorf("stored %q: folders = %q, err = %v", stored, got, err)
		}
		if err := store.UpdateFolders(ctx, "UC1", add("/a")); err != nil {
			t.Errorf("stored %q: %v", stored, err)
		}
		if got, err := store.Folders(ctx, "UC1"); err != nil || !slices.Equal(got, []string{"/a"}) {
			t.Errorf("stored %q, after an update: folders = %q, err = %v", stored, got, err)
		}
	}

	hostState = func() instanceState { return nil }
	if _, err := store.Folders(ctx, "UC1"); err == nil {
		t.Error("no host: want an error, not an empty answer")
	}
	if err := store.UpdateFolders(ctx, "UC1", add("/b")); err == nil {
		t.Error("no host: want an error")
	}
}

// pinchflatChannel is a channel with two uploads on one day whose files are
// numbered the other way round than the listing would number them.
func pinchflatChannel(t *testing.T) (api *slowAPI, folder, file string) {
	t.Helper()
	api = newSlowAPI(t)
	folder = filepath.Join(t.TempDir(), "Babish")
	season := filepath.Join(folder, "Season 2016")
	if err := os.MkdirAll(season, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"s2016e031398 - Reddit AMA.mp4", "s2016e031399 - Croque Madame.mp4"} {
		file = filepath.Join(season, name)
		if err := os.WriteFile(file, nil, 0644); err != nil {
			t.Fatal(err)
		}
	}
	return api, folder, file
}

const babish = "UCA94TZluH5eQtkQpaCZQfRw"

func checkBabish(t *testing.T, s *metadataServer, when string) {
	t.Helper()
	got, err := s.GetEpisodes(t.Context(), &pluginv1.GetEpisodesRequest{SeriesProviderId: babish, SeasonNumber: 2016})
	if err != nil || len(got.GetEpisodes()) != 2 ||
		got.Episodes[0].GetEpisodeNumber() != 31398 || got.Episodes[0].GetProviderId() != "reddit00001" ||
		got.Episodes[1].GetEpisodeNumber() != 31399 || got.Episodes[1].GetProviderId() != "croque00001" {
		t.Errorf("%s: %+v, %v", when, got.GetEpisodes(), err)
	}
}

// Silo stops an idle plugin, and its refresh of one season names no file.
func TestPinchflatSeasonRefreshInTheNextProcess(t *testing.T) {
	_, folder, file := pinchflatChannel(t)
	host := connectHost(t)
	settings := map[string]any{"api_key": "k", "seasons": "pinchflat"}
	s := configuredWith(t, settings)
	if _, err := s.GetMetadata(t.Context(), &pluginv1.GetMetadataRequest{ItemType: "series", ProviderId: babish, FilePath: file}); err != nil {
		t.Fatal(err)
	}
	checkBabish(t, s, "series refresh")
	checkBabish(t, configuredWith(t, settings), "season refresh in the next process")

	// Silo keeps its episodes when a lookup fails as Unavailable, and retries.
	season := &pluginv1.GetEpisodesRequest{SeriesProviderId: babish, SeasonNumber: 2016}
	host.set(func() { host.down = true })
	if got, err := configuredWith(t, settings).GetEpisodes(t.Context(), season); status.Code(err) != codes.Unavailable {
		t.Errorf("state store down: %+v, %v", got.GetEpisodes(), err)
	}
	host.set(func() { host.down = false })
	if err := os.Rename(folder, folder+" gone"); err != nil {
		t.Fatal(err)
	}
	if got, err := configuredWith(t, settings).GetEpisodes(t.Context(), season); status.Code(err) != codes.Unavailable {
		t.Errorf("folder gone: %+v, %v", got.GetEpisodes(), err)
	}
}

func TestPinchflatFirstSaveMustSucceedBeforeReturningNumbers(t *testing.T) {
	_, _, file := pinchflatChannel(t)
	host := connectHost(t)
	settings := map[string]any{"api_key": "k", "seasons": "pinchflat"}
	s := configuredWith(t, settings)
	host.set(func() { host.down = true })
	got, err := s.GetMetadata(t.Context(), &pluginv1.GetMetadataRequest{ItemType: "series", ProviderId: babish, FilePath: file})
	if got.GetItem() != nil || status.Code(err) != codes.Unavailable {
		t.Fatalf("initial save: item = %v, err = %v", got.GetItem(), err)
	}
	episodes, err := s.GetEpisodes(t.Context(), &pluginv1.GetEpisodesRequest{SeriesProviderId: babish, SeasonNumber: 2016})
	if len(episodes.GetEpisodes()) != 0 || status.Code(err) != codes.Unavailable {
		t.Fatalf("while save pending: episodes = %v, err = %v", episodes.GetEpisodes(), err)
	}
	host.set(func() { host.down = false })
	checkBabish(t, s, "pathless retry")
	checkBabish(t, configuredWith(t, settings), "after restart")
}

// A large channel's first listing outlasts Silo's wait for the series. Silo
// then asks for the episodes, which must have the files' numbers.
func TestPinchflatSeriesLookupOutOfTime(t *testing.T) {
	api, _, file := pinchflatChannel(t)
	connectHost(t)
	s := configuredWith(t, map[string]any{"api_key": "k", "seasons": "pinchflat"})
	release := api.hold()
	// The plugin answers two seconds before Silo's deadline.
	ctx, cancel := context.WithTimeout(t.Context(), 2100*time.Millisecond)
	defer cancel()
	_, err := s.GetMetadata(ctx, &pluginv1.GetMetadataRequest{ItemType: "series", ProviderId: babish, FilePath: file})
	release()
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("series lookup: err = %v, want it out of time", err)
	}
	checkBabish(t, s, "episodes after it")
}
