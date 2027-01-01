package youtube

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func errorServer(t *testing.T, status int, body string) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return NewClient(server.URL, "k", server.Client())
}

// Google's errors name the key's problem in an ErrorInfo detail.
func TestAPIErrorsSayWhatWentWrong(t *testing.T) {
	cases := []struct {
		name, body                      string
		status                          int
		quota, rateLimited, keyRejected bool
	}{
		{"invalid key", `{"error":{"code":400,"message":"API key not valid. Please pass a valid API key.","errors":[{"reason":"badRequest"}],"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"API_KEY_INVALID"}]}}`, 400, false, false, true},
		{"API not enabled", `{"error":{"code":403,"message":"YouTube Data API v3 has not been used in project 1 before or it is disabled.","errors":[{"reason":"accessNotConfigured"}],"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SERVICE_DISABLED"}]}}`, 403, false, false, true},
		{"quota", `{"error":{"code":403,"message":"You have exceeded your quota.","errors":[{"reason":"quotaExceeded"}]}}`, 403, true, false, false},
		{"private playlist", `{"error":{"code":403,"message":"The playlist is private.","errors":[{"reason":"playlistItemsNotAccessible"}]}}`, 403, false, false, false},
	}
	for _, tc := range cases {
		err := errorServer(t, tc.status, tc.body).CheckKey(context.Background())
		var apiErr *APIError
		if !errors.As(err, &apiErr) {
			t.Fatalf("%s: err = %v, want an APIError", tc.name, err)
		}
		if apiErr.QuotaExceeded() != tc.quota || apiErr.RateLimited() != tc.rateLimited || apiErr.KeyRejected() != tc.keyRejected {
			t.Errorf("%s: quota %v, rate limited %v, key rejected %v", tc.name, apiErr.QuotaExceeded(), apiErr.RateLimited(), apiErr.KeyRejected())
		}
	}
}

// A call that reaches no server is marked as such, so the plugin can tell
// Silo to try again later.
func TestUnreachableAPIIsARequestFailure(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL
	server.Close()
	client := NewClient(url, "k", nil)
	client.backoff = func(int) time.Duration { return 0 }
	if err := client.CheckKey(context.Background()); !errors.Is(err, ErrRequestFailed) {
		t.Fatalf("err = %v, want ErrRequestFailed", err)
	}
}

// An answer that is not the API's JSON, such as a proxy's error page, is no
// answer: it is asked again, and then reported as a failed request, which
// Silo retries. Reported as anything else it counts as permanent, and three
// of those park a folder.
func TestUnreadableAnswerIsARequestFailure(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte("<html><body>502 Bad Gateway</body></html>"))
	}))
	t.Cleanup(server.Close)
	client := NewClient(server.URL, "k", server.Client())
	client.backoff = func(int) time.Duration { return 0 }
	if err := client.CheckKey(context.Background()); !errors.Is(err, ErrRequestFailed) {
		t.Fatalf("err = %v, want ErrRequestFailed", err)
	}
	if calls.Load() != maxAttempts {
		t.Errorf("%d requests, want %d", calls.Load(), maxAttempts)
	}
}

// Every call asks for the values the plugin reads and no others: a listing's
// page is otherwise mostly descriptions and thumbnails it never uses.
func TestEveryCallNamesItsFields(t *testing.T) {
	var mu sync.Mutex
	asked := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked[r.URL.Path[1:]] = r.URL.Query().Get("fields")
		mu.Unlock()
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	t.Cleanup(server.Close)
	c := NewClient(server.URL, "k", server.Client())
	ctx := context.Background()
	_, _ = c.Channels(ctx, []string{checkKeyChannel})
	_, _ = c.Playlists(ctx, []string{"PL22J3VaeABQD_IZs7y60I3lUrrFTzkpat"})
	_, _ = c.PlaylistPage(ctx, "UUBR8-60-B28hp2BmDPdntcQ", "")
	_, _ = c.Videos(ctx, []string{"0bNNs5GTru0"})
	_, _ = c.SearchChannels(ctx, "name", 5)
	mu.Lock()
	defer mu.Unlock()
	for _, resource := range []string{"channels", "playlists", "playlistItems", "videos", "search"} {
		if asked[resource] == "" {
			t.Errorf("%s was asked without fields", resource)
		}
	}
	for resource, unused := range map[string]string{"playlistItems": "description", "videos": "tags", "channels": "country"} {
		if strings.Contains(asked[resource], unused) {
			t.Errorf("%s asks for %s, which nothing reads: %s", resource, unused, asked[resource])
		}
	}
}

// Searches and other reads use separate quotas. Count an error the API
// answers, excluding quota refusals and calls that reached no server.
func TestUsageCountsQuotaUnits(t *testing.T) {
	var refuse atomic.Value
	refuse.Store("")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if reason := refuse.Load().(string); reason != "" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":403,"message":"no","errors":[{"reason":"` + reason + `"}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	usage := &Usage{}
	c := NewClient(server.URL, "k", server.Client()).CountInto(usage)
	c.backoff = func(int) time.Duration { return 0 }
	ctx := context.Background()

	_, _ = c.Channels(ctx, []string{checkKeyChannel})
	_, _ = c.PlaylistPage(ctx, "UUBR8-60-B28hp2BmDPdntcQ", "")
	_, _ = c.PlaylistPage(ctx, "UUBR8-60-B28hp2BmDPdntcQ", "page2")
	_, _ = c.SearchChannels(ctx, "name", 5)
	if total, searches, byCall := usage.TakeCounts(); total != 3 || searches != 1 || byCall != "channels=1 playlistItems=2 search=1" {
		t.Errorf("usage = %d general, %d searches (%s), want 3 general and 1 search", total, searches, byCall)
	}
	if total, byCall := usage.Take(); total != 0 || byCall != "" {
		t.Errorf("taken twice: %d (%s), want nothing", total, byCall)
	}

	refuse.Store("playlistItemsNotAccessible")
	_, _ = c.PlaylistPage(ctx, "PLprivate0000000000", "")
	refuse.Store("quotaExceeded")
	_, _ = c.Videos(ctx, []string{"0bNNs5GTru0"})
	server.Close()
	_, _ = c.Videos(ctx, []string{"0bNNs5GTru0"})
	if total, byCall := usage.Take(); total != 1 || byCall != "playlistItems=1" {
		t.Errorf("after an error, a quota refusal and an outage: %d (%s), want playlistItems=1", total, byCall)
	}
}

func TestAvailableStepsDownPastMissingThumbnails(t *testing.T) {
	thumbs := Thumbnails{
		"default":  {URL: "https://i.ytimg.com/vi/x/default.jpg"},
		"medium":   {URL: "https://i.ytimg.com/vi/x/mqdefault.jpg"},
		"high":     {URL: "https://i.ytimg.com/vi/x/hqdefault.jpg", Width: 480, Height: 360},
		"standard": {URL: "https://i.ytimg.com/vi/x/sddefault.jpg"},
		"maxres":   {URL: "https://i.ytimg.com/vi/x/maxresdefault.jpg"},
	}
	answers := func(missing map[string]bool, failing string) ImageCheck {
		return func(_ context.Context, url string) (bool, error) {
			if strings.HasSuffix(url, "/"+failing) {
				return false, errors.New("timeout")
			}
			return !missing[url[strings.LastIndex(url, "/")+1:]], nil
		}
	}
	ctx := context.Background()

	got := thumbs.Available(ctx, answers(map[string]bool{"maxresdefault.jpg": true, "sddefault.jpg": true}, ""))
	if best := got.Best(); best.URL != "https://i.ytimg.com/vi/x/hqdefault.jpg" || best.Width != 480 {
		t.Errorf("maxres and standard missing: best = %+v, want hqdefault", best)
	}
	if len(thumbs) != 5 {
		t.Errorf("the thumbnails given were changed: %v", thumbs)
	}

	got = thumbs.Available(ctx, answers(map[string]bool{"maxresdefault.jpg": true, "sddefault.jpg": true, "hqdefault.jpg": true}, ""))
	if best := got.Best(); best.URL != "https://i.ytimg.com/vi/x/mqdefault.jpg" {
		t.Errorf("only medium and default there: best = %+v, want mqdefault", best)
	}

	all := map[string]bool{"maxresdefault.jpg": true, "sddefault.jpg": true, "hqdefault.jpg": true, "mqdefault.jpg": true, "default.jpg": true}
	if best := thumbs.Available(ctx, answers(all, "")).Best(); best.URL != "" {
		t.Errorf("none there: best = %+v, want none", best)
	}

	if best := thumbs.Available(ctx, answers(map[string]bool{"maxresdefault.jpg": true}, "sddefault.jpg")).Best(); best.URL != "https://i.ytimg.com/vi/x/sddefault.jpg" {
		t.Errorf("standard unchecked: best = %+v, want sddefault kept", best)
	}

	calls := 0
	counting := func(context.Context, string) (bool, error) { calls++; return true, nil }
	if best := thumbs.Available(ctx, counting).Best(); best.URL != "https://i.ytimg.com/vi/x/maxresdefault.jpg" || calls != 1 {
		t.Errorf("maxres there: best = %+v after %d checks, want maxres after 1", best, calls)
	}
}

func TestHeadImageCheck(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("method = %s, want HEAD", r.Method)
		}
		switch r.URL.Path {
		case "/there.jpg":
		case "/missing.jpg":
			http.NotFound(w, r)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(server.Close)
	check := HeadImageCheck(server.Client())
	ctx := context.Background()
	if found, err := check(ctx, server.URL+"/there.jpg"); !found || err != nil {
		t.Errorf("there: %v, %v", found, err)
	}
	if found, err := check(ctx, server.URL+"/missing.jpg"); found || err != nil {
		t.Errorf("missing: %v, %v", found, err)
	}
	if _, err := check(ctx, server.URL+"/busy.jpg"); err == nil {
		t.Error("503: no error")
	}
}
