package provider

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/collisionc/silo-plugin-metadata-youtube/youtube"
)

func newRatedProvider(t *testing.T, other string, setup func(*fakeYouTube)) *Provider {
	t.Helper()
	fake := &fakeYouTube{calls: map[string]int{}}
	if setup != nil {
		setup(fake)
	}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return New(youtube.NewClient(server.URL, testKey, server.Client()), time.UTC, WithOtherRating(other))
}

// A channel made for kids is TV-Y, so a child's profile with a rating
// ceiling sees it; other channels get the configured rating, none by default.
func TestSeriesContentRating(t *testing.T) {
	cases := []struct {
		name  string
		kids  bool
		other string
		want  string
	}{
		{"kids channel", true, "", KidsRating},
		{"kids channel, other rating set", true, "TV-PG", KidsRating},
		{"other channel, nothing set", false, "", ""},
		{"other channel, TV-G", false, "TV-G", "TV-G"},
		{"other channel, unknown value", false, "PG-13", ""},
	}
	for _, tc := range cases {
		p := newRatedProvider(t, tc.other, func(f *fakeYouTube) { f.kids = tc.kids })
		for _, id := range []string{channelID, uploadsID, playlistID} {
			detail, err := p.SeriesDetail(context.Background(), id)
			if err != nil {
				t.Fatalf("%s %s: %v", tc.name, id, err)
			}
			if detail.ContentRating != tc.want {
				t.Errorf("%s %s: rating = %q, want %q", tc.name, id, detail.ContentRating, tc.want)
			}
		}
	}
}

// A playlist takes its owner's audience setting, looked up once.
func TestPlaylistRatingAsksForTheOwnerOnce(t *testing.T) {
	fake := &fakeYouTube{calls: map[string]int{}, kids: true}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	p := New(youtube.NewClient(server.URL, testKey, server.Client()), time.UTC)
	for range 3 {
		series, err := p.SeriesByID(context.Background(), playlistID)
		if err != nil {
			t.Fatal(err)
		}
		if rating, err := p.ContentRating(context.Background(), series); err != nil || rating != KidsRating {
			t.Fatalf("rating = %q, %v", rating, err)
		}
	}
	if n := fake.count("channels"); n != 1 {
		t.Errorf("channels calls = %d, want 1", n)
	}
}

// A video as a movie: age-restricted is TV-MA, whatever else it says.
func TestMovieContentRating(t *testing.T) {
	p := newRatedProvider(t, "TV-G", func(f *fakeYouTube) {
		f.kidsVideos = map[string]bool{"kidsvideo01": true, "bothflags01": true}
		f.ageRestricted = map[string]bool{"adultvideo1": true, "bothflags01": true}
	})
	for id, want := range map[string]string{
		"kidsvideo01": KidsRating,
		"adultvideo1": AgeRestrictedRating,
		"bothflags01": AgeRestrictedRating,
		"plainvideo1": "TV-G",
	} {
		movie, err := p.Movie(context.Background(), id)
		if err != nil || movie == nil {
			t.Fatalf("%s: %v", id, err)
		}
		if movie.ContentRating != want {
			t.Errorf("%s: rating = %q, want %q", id, movie.ContentRating, want)
		}
	}
}

func TestParseOtherRating(t *testing.T) {
	for value, want := range map[string]string{"": "", "none": "", "TV-G": "TV-G", "TV-PG": "TV-PG", "TV-14": "TV-14", "TV-MA": "TV-MA", "TV-Y": "", "tv-g": ""} {
		if got := ParseOtherRating(value); got != want {
			t.Errorf("ParseOtherRating(%q) = %q, want %q", value, got, want)
		}
	}
}
