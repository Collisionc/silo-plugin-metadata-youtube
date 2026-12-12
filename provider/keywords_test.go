package provider

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestChannelKeywordsKeepsAFewThatSayWhatItIsAbout(t *testing.T) {
	cases := []struct {
		name, raw, title string
		want             []string
	}{
		{"phrases in quotes", `lego "lego technic" "great ball contraption"`, "Brick Experiment Channel",
			[]string{"lego", "lego technic", "great ball contraption"}},
		{"noise goes", `youtube video videos subscribe shorts 4k "new video" funny lego`, "Some Channel",
			[]string{"lego"}},
		{"the channel's own name goes", `"brick experiment channel" brick experiment lego`, "Brick Experiment Channel",
			[]string{"lego"}},
		{"links, handles, hashtags and numbers go", `https://example.com www.example.com @me #lego 2024 123 marbles`, "Jelle's Marble Runs",
			[]string{"marbles"}},
		{"too short, too long, too many words", `ab "one two three four" averyveryveryverylongkeywordthatgoesonandon trucks`, "twentytrucks",
			[]string{}},
		{"case repeats go", `Trucks trucks TRUCKS diggers`, "Mega Machines Channel",
			[]string{"Trucks", "diggers"}},
		{"commas too", `science,engineering, "civil engineering"`, "Practical Engineering",
			[]string{"science", "civil engineering"}},
		{"none", ``, "Anything", []string{}},
	}
	for _, tc := range cases {
		got := channelKeywords(tc.raw, tc.title)
		if got == nil {
			got = []string{}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: keywords = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestChannelKeywordsAreCapped(t *testing.T) {
	var words []string
	for _, w := range strings.Fields("alpha bravo charlie delta echo foxtrot golf hotel india juliet kilo lima mike") {
		words = append(words, w)
	}
	got := channelKeywords(strings.Join(words, " "), "Test")
	if len(got) != maxKeywords || got[0] != "alpha" || got[maxKeywords-1] != "juliet" {
		t.Errorf("keywords = %q, want the first %d", got, maxKeywords)
	}
}

func TestSeriesCarriesTheChannelsKeywords(t *testing.T) {
	p := newRatedProvider(t, "", func(f *fakeYouTube) { f.keywords = `lego "lego technic" youtube` })
	detail, err := p.SeriesDetail(context.Background(), channelID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(detail.Keywords, []string{"lego", "lego technic"}) {
		t.Errorf("keywords = %q", detail.Keywords)
	}
}
