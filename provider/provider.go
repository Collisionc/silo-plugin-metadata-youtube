// Package provider turns YouTube channels and playlists into Silo series:
// the channel (or playlist) is the series, each year with uploads is a
// season, and each video an episode dated by its upload.
package provider

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/collisionc/silo-plugin-metadata-youtube/youtube"
)

// ProviderKey is the provider-ID key this plugin stores (its capability ID).
const ProviderKey = "youtube"

const (
	// listingTTL is how long a listing is used without asking YouTube. After
	// it the listing's first page is asked for, one call, and when that shows
	// nothing new the listing is used for another listingTTL, until it is
	// listingMaxAge old: then it is listed whole again, since a change deep in
	// a playlist does not show on its first page.
	listingTTL    = time.Hour
	listingMaxAge = 24 * time.Hour
	detailTTL     = 24 * time.Hour
	seriesTTL     = 6 * time.Hour
	// searchLimit is how many channels a free-text search offers.
	searchLimit = 5
	// searchTTL is how long a free-text search's answer is kept, an empty one
	// too. Silo searches again each time it scans a folder it has not
	// matched. One busy folder could exhaust the daily search allowance.
	searchTTL = time.Hour
)

// The caches' sizes are bounded, so a server with very many channels cannot
// grow the plugin's memory without end. A full cache drops its expired
// entries, and when that frees nothing it starts again empty: the cost is
// quota, a few units per channel listed again.
const (
	maxCachedSeries   = 2000
	maxCachedListings = 2000
	maxCachedVideos   = 25000
	maxCachedSearches = 1000
	maxCachedNFOs     = 50000
)

// videoBatch is how many videos one videos.list call looks up.
const videoBatch = 50

// Provider answers Silo's metadata calls from the YouTube Data API, with an
// in-memory cache so one library refresh does not list a channel once per
// season.
type Provider struct {
	yt       *youtube.Client
	loc      *time.Location
	mode     SeasonMode
	backdrop Backdrop
	now      func() time.Time
	work     *background

	mu       sync.Mutex
	series   map[string]cached[*Series]
	listings map[string]cached[listing]
	videos   map[string]cached[youtube.Video]
	// searches holds the channel IDs a free-text search found, by query.
	searches map[string]cached[[]string]
	// folders holds each series' folders, by its ID (see RememberSeriesFile).
	// Unlike the caches it is never emptied: what Silo named once cannot be
	// asked for again.
	folders     map[string]seriesFolders
	folderStore FolderStore
	// nfos holds what each NFO file said, by its path.
	nfos map[string]cached[nfoRecord]

	// overviewLimit is the most characters of a video's description an
	// episode carries; 0 for all of it.
	overviewLimit int

	// otherRating is the content rating of what is not made for kids; ""
	// for none.
	otherRating string

	// warn reports what an answer does not show: a listing cut short,
	// episodes sent without their details. It takes a message and key-value
	// pairs, as a logger's Warn does.
	warn func(msg string, keyvals ...any)
	// maxPages is the most pages of one listing that are fetched.
	maxPages int
	// thumbnailCheck, when set, checks a video's largest thumbnail before
	// it is offered, and steps down to the next size when it is missing.
	thumbnailCheck youtube.ImageCheck
}

type cached[T any] struct {
	value   T
	expires time.Time
}

// put stores value under key in m until expires, making room first when m
// holds limit entries: the expired ones go, and if none had, all of them.
// The caller holds p.mu.
func put[T any](m map[string]cached[T], key string, value T, now, expires time.Time, limit int) {
	if _, ok := m[key]; !ok && len(m) >= limit {
		for k, entry := range m {
			if now.After(entry.expires) {
				delete(m, k)
			}
		}
		if len(m) >= limit {
			clear(m)
		}
	}
	m[key] = cached[T]{value: value, expires: expires}
}

// Backdrop chooses a series' background art.
type Backdrop string

const (
	// NoBackdrop leaves the series without background art, so its text sits
	// on a plain background. The default: channel banners and thumbnails are
	// full of logos and lettering that make the overview hard to read.
	NoBackdrop Backdrop = "none"
	// BannerBackdrop uses the channel's banner.
	BannerBackdrop Backdrop = "banner"
	// VideoBackdrop uses the newest upload's thumbnail.
	VideoBackdrop Backdrop = "video"
)

// ParseBackdrop reads a configured backdrop; unknown or empty means none.
func ParseBackdrop(value string) Backdrop {
	switch Backdrop(value) {
	case BannerBackdrop, VideoBackdrop:
		return Backdrop(value)
	}
	return NoBackdrop
}

// Option adjusts a Provider.
type Option func(*Provider)

// WithSeasonMode sets how uploads are grouped and numbered.
func WithSeasonMode(mode SeasonMode) Option { return func(p *Provider) { p.mode = mode } }

// WithEpisodeOverviewLimit cuts an episode's overview, the video's
// description, to at most limit characters; 0 keeps all of it. Silo asks for
// a season's episodes at every scan of the folder, and in one season that is
// the whole channel: 6,000 descriptions of 2,400 characters are 15 MB an
// answer, most of it the links and hashtags a description ends with.
func WithEpisodeOverviewLimit(limit int) Option {
	return func(p *Provider) { p.overviewLimit = max(limit, 0) }
}

// EpisodeOverview is a video's description as an episode's overview: trimmed,
// and cut to the configured length.
func (p *Provider) EpisodeOverview(description string) string {
	return shorten(strings.TrimSpace(description), p.overviewLimit)
}

// shorten cuts text to at most limit characters (0 for no limit): at the end
// of a paragraph, a line or a sentence, when that keeps at least a third of
// what the limit allows, and otherwise at a word, with "…" to say so.
func shorten(text string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(text) <= limit {
		return text
	}
	kept := string([]rune(text)[:limit])
	for _, end := range []string{"\n\n", "\n", ". ", "! ", "? "} {
		if i := strings.LastIndex(kept, end); i >= len(kept)/3 {
			return strings.TrimRight(kept[:i+len(strings.TrimRight(end, " \n"))], " \t\r\n")
		}
	}
	if i := strings.LastIndexAny(kept, " \t"); i >= len(kept)/2 {
		kept = kept[:i]
	}
	return strings.TrimRight(kept, " \t\r\n,;:-") + "…"
}

// WithWarnings sends the provider's warnings to warn: a message and
// key-value pairs. Without it they are dropped.
func WithWarnings(warn func(msg string, keyvals ...any)) Option {
	return func(p *Provider) {
		if warn != nil {
			p.warn = warn
		}
	}
}

// WithOtherRating sets the content rating of a channel, playlist or video
// that is not made for kids; "" sends none.
func WithOtherRating(rating string) Option {
	return func(p *Provider) { p.otherRating = ParseOtherRating(rating) }
}

// WithThumbnailCheck has each video's thumbnail checked as its details are
// fetched, so that a still, poster or backdrop is a size that is there.
func WithThumbnailCheck(check youtube.ImageCheck) Option {
	return func(p *Provider) { p.thumbnailCheck = check }
}

// WithBackdrop sets the series background art.
func WithBackdrop(backdrop Backdrop) Option { return func(p *Provider) { p.backdrop = backdrop } }

// New returns a provider using client, dating uploads in loc (UTC when nil).
// By default seasons are years and series have no backdrop.
func New(client *youtube.Client, loc *time.Location, options ...Option) *Provider {
	if loc == nil {
		loc = time.UTC
	}
	p := &Provider{
		yt:       client,
		loc:      loc,
		mode:     SeasonsByYear,
		backdrop: NoBackdrop,
		now:      time.Now,
		warn:     func(string, ...any) {},
		maxPages: youtube.MaxPlaylistPages,
		work:     newBackground(),
		series:   make(map[string]cached[*Series]),
		listings: make(map[string]cached[listing]),
		videos:   make(map[string]cached[youtube.Video]),
		searches: make(map[string]cached[[]string]),
		folders:  make(map[string]seriesFolders),
		nfos:     make(map[string]cached[nfoRecord]),
	}
	for _, option := range options {
		option(p)
	}
	return p
}

// Series is a channel or playlist as a Silo series.
type Series struct {
	ID          string
	Kind        youtube.RefKind // RefChannel or RefPlaylist
	Title       string
	Overview    string
	ChannelID   string // the channel itself, or the playlist's owner
	ChannelName string
	PosterURL   string
	BannerURL   string
	Published   time.Time
	// PlaylistID lists the series' videos: a channel's uploads playlist, or
	// the playlist itself.
	PlaylistID string
	// MadeForKids is the channel's audience setting; for a playlist, see
	// Provider.ContentRating.
	MadeForKids bool
	// Keywords are the channel's own, with the noise taken out (see
	// channelKeywords); none for a playlist.
	Keywords []string
}

// SearchHit is one candidate series.
type SearchHit struct {
	ID       string
	Title    string
	Year     int
	Overview string
	ImageURL string
	// Aliases are other titles the hit is known by. Silo accepts a search
	// result only when its title, or one of these, resembles the title on disk
	// closely enough; "BrainBreakLand [UCA94TZluH5eQtkQpaCZQfRw]" scores far
	// too low against "Brain Break Land" on its own.
	Aliases []string
	// IMDbID is the IMDb title ID Silo sent with the search, when the hit is
	// what the search named outright (see claimed); else empty.
	IMDbID string
}

// IMDbKey is the provider-ID key Silo keeps an item's IMDb title ID under.
const IMDbKey = "imdb"

// An IMDb title ID. People (nm...) and companies (co...) are not titles.
var imdbTitleIDRe = regexp.MustCompile(`^tt[0-9]{7,10}$`)

// claimed gives the first hit, the series or video a search named outright,
// the IMDb title ID Silo sent with the search: one it read from the folder's
// name ("Channel {imdb-tt1234567} {yt-UC...}") or already keeps for the item.
// With such an ID Silo accepts only a candidate that carries it, so a folder
// tagged with both would otherwise never match; and the folder itself says
// the two are one. Free-text search results get no ID: nothing says which of
// them it belongs to.
func claimed(hits []SearchHit, providerIDs map[string]string) []SearchHit {
	imdb := strings.ToLower(strings.TrimSpace(providerIDs[IMDbKey]))
	if len(hits) > 0 && imdbTitleIDRe.MatchString(imdb) {
		hits[0].IMDbID = imdb
	}
	return hits
}

// Search finds the series a library folder (or an administrator's search)
// names. In order: a YouTube ID already stored for the item, a playlist or
// channel ID or @handle in the text (a [youtube-UC...] folder tag, a pasted
// URL), the channel of a video whose URL the text holds, and finally a
// YouTube channel search for the text without its bracketed tags.
func (p *Provider) Search(ctx context.Context, query string, providerIDs map[string]string) ([]SearchHit, error) {
	if id := strings.TrimSpace(providerIDs[ProviderKey]); id != "" {
		series, err := p.SeriesByID(ctx, id)
		if err != nil || series == nil {
			return nil, err
		}
		return claimed([]SearchHit{series.identified(query)}, providerIDs), nil
	}

	if ref, ok := youtube.ParseRef(query); ok {
		var (
			series *Series
			err    error
		)
		switch ref.Kind {
		case youtube.RefHandle:
			series, err = p.seriesByHandle(ctx, ref.ID)
		default:
			series, err = p.SeriesByID(ctx, ref.ID)
		}
		if err != nil || series == nil {
			return nil, err
		}
		return claimed(series.namedHits(query), providerIDs), nil
	}

	// A video's URL, pasted into Silo's Match, names the channel it is on.
	if id, ok := youtube.VideoIDFromURL(query); ok {
		video, found, err := p.Video(ctx, id)
		if err != nil || !found || !youtube.IsChannelID(video.Snippet.ChannelID) {
			return nil, err
		}
		series, err := p.SeriesByID(ctx, video.Snippet.ChannelID)
		if err != nil || series == nil {
			return nil, err
		}
		return claimed(series.namedHits(query), providerIDs), nil
	}

	if series, err := p.repairedSeries(ctx, query); err != nil || series != nil {
		if series == nil {
			return nil, err
		}
		return claimed(series.namedHits(query), providerIDs), nil
	}

	text := youtube.CleanQuery(query)
	if text == "" {
		return nil, nil
	}
	ids, err := p.searchChannels(ctx, text)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	// The channels a kept search found are kept too (seriesTTL): a folder
	// scanned again within the hour costs no unit at all.
	found := make(map[string]*Series, len(ids))
	var unknown []string
	for _, id := range ids {
		if series, ok := p.cachedSeries(id); ok {
			found[id] = series
		} else {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) > 0 {
		channels, err := p.yt.Channels(ctx, unknown)
		if err != nil {
			return nil, err
		}
		for _, ch := range channels {
			series := seriesFromChannel(ch)
			p.storeSeries(series)
			found[series.ID] = series
		}
	}
	hits := make([]SearchHit, 0, len(ids))
	existing := make([]string, 0, len(ids))
	for _, id := range ids { // keep YouTube's ranking
		series, ok := found[id]
		if !ok {
			continue
		}
		existing = append(existing, id)
		hit := series.hit()
		// The folder is the channel's name run together or punctuated
		// differently ("BrainBreakLand" for "Brain Break Land"): the same
		// name, which Silo's title comparison would not see.
		if compact(text) != "" && compact(text) == compact(series.Title) && text != series.Title {
			hit.Aliases = []string{text}
		}
		hits = append(hits, hit)
	}
	if len(existing) < len(ids) {
		// A result YouTube no longer has is not asked about again.
		p.keepSearch(text, existing)
	}
	return hits, nil
}

// namedHits answers a query that named a series outright. A channel comes
// with its uploads playlist as a second, real candidate, and a playlist with
// its owner's uploads playlist.
//
// Silo accepts a lone search result automatically only at a match score of
// 70. A YouTube channel cannot reach that: an exact title is worth 45, one
// provider 12 and having an ID 5, while the points for a matching year, a
// trusted TMDB/TVDB/IMDb ID or a second provider never apply to it. With
// several candidates Silo instead takes the best when it scores at least 55
// and leads the next by 15. The channel, carrying the folder title as an
// exact alias, scores 62; its uploads playlist, "Uploads from <channel>",
// scores far lower against the folder title, so the channel wins. Choosing
// the playlist by hand in Silo's Match dialog also works: it lists the same
// videos. A named playlist wins over its owner's uploads the same way.
func (s *Series) namedHits(query string) []SearchHit {
	hits := []SearchHit{s.identified(query)}
	if uploads := s.uploadsSeries(); uploads != nil {
		hits = append(hits, uploads.hit())
	} else if uploads := s.ownerUploads(); uploads != nil {
		hits = append(hits, uploads.hit())
	}
	return hits
}

// ownerUploads is the uploads playlist of the channel owning a playlist; nil
// for a channel, an ownerless playlist (a mix) or an uploads playlist itself.
// It is only a search candidate: chosen, SeriesByID builds it from the
// channel.
func (s *Series) ownerUploads() *Series {
	if s.Kind != youtube.RefPlaylist || s.ChannelName == "" {
		return nil
	}
	id := youtube.UploadsPlaylistFor(s.ChannelID)
	if id == "" || id == s.ID {
		return nil
	}
	return &Series{
		ID:          id,
		Kind:        youtube.RefPlaylist,
		Title:       "Uploads from " + s.ChannelName,
		ChannelID:   s.ChannelID,
		ChannelName: s.ChannelName,
		PlaylistID:  id,
	}
}

// uploadsSeries is a channel's uploads playlist as a series of its own; nil
// for a playlist.
func (s *Series) uploadsSeries() *Series {
	if s.Kind != youtube.RefChannel || s.PlaylistID == "" || s.PlaylistID == s.ID {
		return nil
	}
	uploads := *s
	uploads.ID = s.PlaylistID
	uploads.Kind = youtube.RefPlaylist
	uploads.Title = "Uploads from " + s.Title
	uploads.BannerURL = ""
	return &uploads
}

// identified is the hit for a series the query named outright, by an ID,
// URL or @handle in it, or a YouTube ID Silo already stored. The folder title
// itself then names this series, so it goes back as an alias, with and
// without its bracketed tags, and Silo's title comparison accepts the match.
func (s *Series) identified(query string) SearchHit {
	hit := s.hit()
	hit.Aliases = queryAliases(s.Title, query)
	return hit
}

// queryAliases are the aliases of a hit the query named outright: the query
// as it came and without its bracketed tags, unless they are the title.
func queryAliases(title, query string) []string {
	var aliases []string
	seen := map[string]bool{title: true}
	for _, alias := range []string{strings.TrimSpace(query), youtube.CleanQuery(query)} {
		if alias != "" && !seen[alias] {
			seen[alias] = true
			aliases = append(aliases, alias)
		}
	}
	return aliases
}

// compact lowercases s and keeps only its letters and digits.
func compact(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// repairedSeries finds the series behind a tag whose underscores Silo turned
// into spaces ([UC8WBLj aquoUjJkXPXMC5aA]): it looks every rebuilt candidate
// up in one call per kind (1 quota unit each) and takes the one that exists.
func (p *Provider) repairedSeries(ctx context.Context, query string) (*Series, error) {
	var channels, playlists []string
	for _, ref := range youtube.RepairedRefs(query) {
		if ref.Kind == youtube.RefChannel {
			channels = append(channels, ref.ID)
		} else {
			playlists = append(playlists, ref.ID)
		}
	}
	if len(playlists) > 0 {
		found, err := p.yt.Playlists(ctx, playlists)
		if err != nil {
			return nil, err
		}
		if len(found) > 0 {
			series := seriesFromPlaylist(found[0])
			p.storeSeries(series)
			return series, nil
		}
	}
	if len(channels) > 0 {
		found, err := p.yt.Channels(ctx, channels)
		if err != nil {
			return nil, err
		}
		if len(found) > 0 {
			series := seriesFromChannel(found[0])
			p.storeSeries(series)
			return series, nil
		}
	}
	return nil, nil
}

func (s *Series) hit() SearchHit {
	year := 0
	if !s.Published.IsZero() {
		year = s.Published.Year()
	}
	return SearchHit{ID: s.ID, Title: s.Title, Year: year, Overview: s.Overview, ImageURL: s.PosterURL}
}

// SeriesByID looks a channel (UC...) or playlist up; nil when YouTube does
// not know it.
func (p *Provider) SeriesByID(ctx context.Context, id string) (*Series, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, nil
	}
	if series, ok := p.cachedSeries(id); ok {
		return series, nil
	}
	if youtube.IsChannelID(id) {
		channels, err := p.yt.Channels(ctx, []string{id})
		if err != nil || len(channels) == 0 {
			return nil, err
		}
		series := seriesFromChannel(channels[0])
		p.storeSeries(series)
		return series, nil
	}
	// A channel's uploads playlist (UU...), offered by namedHits: built from
	// the channel, as the playlist's own record carries no artwork.
	if channelID := channelForUploads(id); channelID != "" {
		channels, err := p.yt.Channels(ctx, []string{channelID})
		if err != nil || len(channels) == 0 {
			return nil, err
		}
		channel := seriesFromChannel(channels[0])
		p.storeSeries(channel)
		if uploads := channel.uploadsSeries(); uploads != nil && uploads.ID == id {
			p.storeSeries(uploads)
			return uploads, nil
		}
	}
	playlists, err := p.yt.Playlists(ctx, []string{id})
	if err != nil || len(playlists) == 0 {
		return nil, err
	}
	series := seriesFromPlaylist(playlists[0])
	p.storeSeries(series)
	return series, nil
}

// channelForUploads returns the channel an uploads playlist ID belongs to.
func channelForUploads(id string) string {
	if len(id) == 24 && strings.HasPrefix(id, "UU") {
		if channel := "UC" + id[2:]; youtube.IsChannelID(channel) {
			return channel
		}
	}
	return ""
}

func (p *Provider) seriesByHandle(ctx context.Context, handle string) (*Series, error) {
	ch, err := p.yt.ChannelByHandle(ctx, handle)
	if err != nil || ch == nil {
		return nil, err
	}
	series := seriesFromChannel(*ch)
	p.storeSeries(series)
	return series, nil
}

func seriesFromChannel(ch youtube.Channel) *Series {
	return &Series{
		ID:          ch.ID,
		Kind:        youtube.RefChannel,
		Title:       ch.Snippet.Title,
		Overview:    strings.TrimSpace(ch.Snippet.Description),
		ChannelID:   ch.ID,
		ChannelName: ch.Snippet.Title,
		PosterURL:   channelAvatar(ch.Snippet.Thumbnails),
		BannerURL:   channelBanner(ch.BrandingSettings.Image.BannerExternalURL),
		Published:   youtube.ParseTime(ch.Snippet.PublishedAt),
		PlaylistID:  ch.UploadsPlaylistID(),
		MadeForKids: ch.Status.MadeForKids,
		Keywords:    channelKeywords(ch.BrandingSettings.Channel.Keywords, ch.Snippet.Title),
	}
}

func seriesFromPlaylist(pl youtube.Playlist) *Series {
	return &Series{
		ID:          pl.ID,
		Kind:        youtube.RefPlaylist,
		Title:       pl.Snippet.Title,
		Overview:    strings.TrimSpace(pl.Snippet.Description),
		ChannelID:   pl.Snippet.ChannelID,
		ChannelName: pl.Snippet.ChannelTitle,
		PosterURL:   pl.Snippet.Thumbnails.Best().URL,
		Published:   youtube.ParseTime(pl.Snippet.PublishedAt),
		PlaylistID:  pl.ID,
	}
}

// channelAvatar is the channel's square avatar at its largest size (800 px,
// under "high"), used as the series poster.
func channelAvatar(thumbs youtube.Thumbnails) string {
	return thumbs.Best().URL
}

// channelBanner asks for the whole banner, at most 2560 px wide, as the
// series backdrop. Without a size suffix the image server returns a 512 px
// thumbnail. "=w2560" never enlarges: a banner uploaded at 2048x1152 comes
// back at that size (checked 2026-11-09). The longer crop suffixes YouTube's
// own pages use are fussy: one with "-nfpr" answers HTTP 400.
func channelBanner(url string) string {
	if url == "" || strings.Contains(url, "=") {
		return url
	}
	return url + "=w2560"
}

// searchChannels runs a free-text channel search, or answers from the last
// hour's searches for the same text (searchTTL), empty answers included. A
// failed search is not kept: the next scan asks again.
func (p *Provider) searchChannels(ctx context.Context, text string) ([]string, error) {
	key := strings.ToLower(text)
	if ids, ok := p.cachedSearch(key); ok {
		return ids, nil
	}
	result, err := p.work.do(ctx, "search:"+key, func(ctx context.Context) (any, error) {
		// Another lookup can finish between the cache miss and joining.
		if ids, ok := p.cachedSearch(key); ok {
			return ids, nil
		}
		ids, err := p.yt.SearchChannels(ctx, text, searchLimit)
		if err != nil {
			return nil, err
		}
		now := p.now()
		p.mu.Lock()
		put(p.searches, key, ids, now, now.Add(searchTTL), maxCachedSearches)
		p.mu.Unlock()
		return ids, nil
	})
	if err != nil {
		return nil, err
	}
	return result.([]string), nil
}

func (p *Provider) cachedSearch(key string) ([]string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry, ok := p.searches[key]
	return entry.value, ok && p.now().Before(entry.expires)
}

// keepSearch replaces the channels kept for a search, for as long as the
// search itself is kept.
func (p *Provider) keepSearch(text string, ids []string) {
	key := strings.ToLower(text)
	p.mu.Lock()
	defer p.mu.Unlock()
	if entry, ok := p.searches[key]; ok {
		p.searches[key] = cached[[]string]{value: ids, expires: entry.expires}
	}
}

func (p *Provider) cachedSeries(id string) (*Series, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry, ok := p.series[id]
	if !ok || p.now().After(entry.expires) {
		return nil, false
	}
	return entry.value, true
}

func (p *Provider) storeSeries(series *Series) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	put(p.series, series.ID, series, now, now.Add(seriesTTL), maxCachedSeries)
}

// listing is a series' videos as last listed, with what its first page
// looked like then.
type listing struct {
	// Cache the ordinary numbers once for all concurrent season requests.
	uploads []NumberedUpload
	// Only a crowded date needs a second slice. The full set lets files
	// and alternate orders pick different uploads for the 100 slots.
	unabridged []NumberedUpload
	// listed is when every page was last fetched.
	listed time.Time
	// Keep every field used for filtering, dating and matching. An item
	// can become public without changing its ID or position.
	total int
	head  []youtube.PlaylistItem
}

func newListing(uploads []Upload, loc *time.Location, mode SeasonMode) listing {
	all := datedUploads(uploads, loc, mode)
	l := listing{uploads: numberWithoutFiles(all, mode)}
	if len(l.uploads) != len(all) {
		l.unabridged = all
	}
	return l
}

func (l listing) candidates() []NumberedUpload {
	if l.unabridged != nil {
		return l.unabridged
	}
	return l.uploads
}

// current reports whether a first page fetched now shows the listing unchanged.
func (l listing) current(page youtube.PlaylistPage) bool {
	return page.Total > 0 && page.Total == l.total && slices.Equal(page.Items, l.head)
}

// Listing returns a series' videos in the configured order.
//
// A channel of thousands of videos takes longer to list (one call per 50)
// than Silo waits for an answer, so the listing runs in the background: when
// ctx's deadline comes first, Listing returns ErrStillWorking, the listing
// goes on, and Silo's next call finds it cached.
func (p *Provider) Listing(ctx context.Context, series *Series) ([]NumberedUpload, error) {
	l, err := p.loadListing(ctx, series)
	if err != nil {
		return nil, err
	}
	return p.numberedIn(ctx, series.ID, l, p.mode)
}

func (p *Provider) loadListing(ctx context.Context, series *Series) (listing, error) {
	p.mu.Lock()
	entry, ok := p.listings[series.ID]
	p.mu.Unlock()
	if ok && p.now().Before(entry.expires) {
		return entry.value, nil
	}
	if series.PlaylistID == "" {
		return listing{}, fmt.Errorf("youtube: %s has no playlist to list", series.ID)
	}
	result, err := p.work.do(ctx, "listing:"+series.ID, func(ctx context.Context) (any, error) {
		return p.fetchListing(ctx, series)
	})
	if errors.Is(err, ErrStillWorking) {
		return listing{}, fmt.Errorf("%w (listing the videos of %s)", ErrStillWorking, series.ID)
	}
	if err != nil {
		return listing{}, err
	}
	return result.(listing), nil
}

// fetchListing brings a series' listing up to date and caches it: with one
// call when the playlist's first page shows nothing has changed since it was
// listed, and otherwise by listing it whole, a call per 50 videos.
func (p *Provider) fetchListing(ctx context.Context, series *Series) (listing, error) {
	channel := series.Kind == youtube.RefChannel || channelForUploads(series.ID) != ""
	first, err := p.yt.PlaylistPage(ctx, series.PlaylistID, "")
	if err != nil {
		var apiErr *youtube.APIError
		// A channel with no public uploads has no uploads playlist.
		if !channel || !errors.As(err, &apiErr) || apiErr.Status != 404 ||
			(apiErr.Reason != "" && apiErr.Reason != "playlistNotFound") {
			return listing{}, err
		}
		first = youtube.PlaylistPage{}
	}
	now := p.now()
	p.mu.Lock()
	known, ok := p.listings[series.ID]
	// An uploads playlist that previously contained videos is not known
	// to be empty. Require a successful response before clearing it.
	if err != nil && len(known.value.uploads) != 0 {
		p.mu.Unlock()
		return listing{}, err
	}
	if ok && known.value.current(first) && now.Sub(known.value.listed) < listingMaxAge {
		known.expires = now.Add(listingTTL)
		p.listings[series.ID] = known
		p.mu.Unlock()
		return known.value, nil
	}
	p.mu.Unlock()

	items := first.Items
	next := first.Next
	for page := 1; next != "" && page < p.maxPages; page++ {
		more, err := p.yt.PlaylistPage(ctx, series.PlaylistID, next)
		if err != nil {
			return listing{}, err
		}
		items = append(items, more.Items...)
		next = more.Next
	}
	if next != "" {
		// Nothing else shows it: the files of the videos left out simply
		// link to no episode.
		p.warn("youtube: a listing was cut short: the playlist has more videos than are listed, and those past the limit have no episode",
			"series", series.ID, "playlist", series.PlaylistID, "listed", len(items), "playlist_size", first.Total)
	}
	// Silo also offers a channel's uploads playlist as an alternative match
	// for the channel. Both must use the same Pinchflat channel numbers.
	playlist := series.Kind == youtube.RefPlaylist && !channel
	uploads := make([]Upload, 0, len(items))
	for i, item := range items {
		if !listable(item) {
			continue
		}
		upload := Upload{
			VideoID:   item.ContentDetails.VideoID,
			Title:     item.Snippet.Title,
			Published: youtube.ParseTime(item.ContentDetails.VideoPublishedAt),
		}
		if playlist {
			upload.PlaylistPosition = i + 1
		}
		uploads = append(uploads, upload)
	}
	l := newListing(uploads, p.loc, p.mode)
	l.total, l.head = first.Total, slices.Clone(first.Items)
	p.mu.Lock()
	now = p.now()
	if ok {
		// Old video details would otherwise overwrite a newly fetched title.
		previous := make(map[string]youtube.PlaylistItem, len(known.value.head))
		for _, item := range known.value.head {
			previous[item.ContentDetails.VideoID] = item
		}
		for _, item := range first.Items {
			id := item.ContentDetails.VideoID
			if old, found := previous[id]; found && old != item {
				delete(p.videos, id)
			}
		}
	}
	l.listed = now
	put(p.listings, series.ID, l, now, now.Add(listingTTL), maxCachedListings)
	p.mu.Unlock()
	return l, nil
}

// listable drops entries for videos that are private or deleted: they keep a
// place in a playlist but have no publish date or details.
func listable(item youtube.PlaylistItem) bool {
	switch item.Status.PrivacyStatus {
	case "private", "privacyStatusUnspecified":
		return false
	}
	return item.ContentDetails.VideoID != "" && item.ContentDetails.VideoPublishedAt != ""
}

// SeriesDetail is a series with the span of its uploads.
type SeriesDetail struct {
	*Series
	// Years are the years with uploads, oldest first.
	Years []int
	// Seasons counts the resolved season numbers. A Pinchflat file can
	// belong to a different year from its publication date.
	Seasons      int
	FirstAirDate string
	LastAirDate  string
	// BackdropURL is the configured background art; empty for none.
	BackdropURL string
	// ContentRating is the series' rating (see ContentRating); empty for
	// none.
	ContentRating string
}

// SeriesDetail looks the series up and lists its videos for its air dates and
// season count.
func (p *Provider) SeriesDetail(ctx context.Context, id string) (*SeriesDetail, error) {
	series, err := p.SeriesByID(ctx, id)
	if err != nil || series == nil {
		return nil, err
	}
	l, err := p.loadListing(ctx, series)
	if err != nil {
		return nil, err
	}
	numbered, err := p.numberedIn(ctx, series.ID, l, p.mode)
	if err != nil {
		return nil, err
	}
	all := l.candidates()
	detail := &SeriesDetail{Series: series, Years: years(all, p.loc), Seasons: len(seasonsOf(numbered))}
	if len(all) > 0 {
		detail.FirstAirDate = all[0].AirDate
		detail.LastAirDate = all[len(all)-1].AirDate
	}
	backdrop, err := p.Backdrop(ctx, series)
	if err != nil {
		return nil, err
	}
	detail.BackdropURL = backdrop
	if detail.ContentRating, err = p.ContentRating(ctx, series); err != nil {
		return nil, err
	}
	return detail, nil
}

func years(listing []NumberedUpload, loc *time.Location) []int {
	var out []int
	for _, upload := range listing {
		year := upload.Published.In(loc).Year()
		if len(out) == 0 || out[len(out)-1] != year {
			out = append(out, year)
		}
	}
	return out
}

// Backdrop returns the series' background art as configured; empty for none.
// The video backdrop is the newest upload's largest thumbnail (one API unit
// the first time, then cached).
func (p *Provider) Backdrop(ctx context.Context, series *Series) (string, error) {
	switch p.backdrop {
	case BannerBackdrop:
		return series.BannerURL, nil
	case VideoBackdrop:
		l, err := p.loadListing(ctx, series)
		listing := l.candidates()
		if err != nil || len(listing) == 0 {
			return "", err
		}
		newest := listing[len(listing)-1]
		// Pinchflat playlist numbers follow playlist order within a day.
		for i := len(listing) - 2; i >= 0 && listing[i].AirDate == newest.AirDate; i-- {
			if listing[i].Published.After(newest.Published) {
				newest = listing[i]
			}
		}
		details, err := p.videoDetails(ctx, []string{newest.VideoID})
		if err != nil {
			return "", err
		}
		return details[newest.VideoID].Snippet.Thumbnails.Best().URL, nil
	}
	return "", nil
}

// Season is one year of uploads.
type Season struct {
	Number  int
	AirDate string
	Count   int
}

// Seasons lists the years a series has uploads in, in the configured order.
func (p *Provider) Seasons(ctx context.Context, id string) ([]Season, error) {
	return p.SeasonsIn(ctx, id, p.mode)
}

// SeasonsIn lists a series' seasons in the given order: its years, or the
// one season.
func (p *Provider) SeasonsIn(ctx context.Context, id string, mode SeasonMode) ([]Season, error) {
	series, err := p.SeriesByID(ctx, id)
	if err != nil || series == nil {
		return nil, err
	}
	l, err := p.loadListing(ctx, series)
	if err != nil {
		return nil, err
	}
	numbered, err := p.numberedIn(ctx, series.ID, l, mode)
	if err != nil {
		return nil, err
	}
	return seasonsOf(numbered), nil
}

func seasonsOf(numbered []NumberedUpload) []Season {
	var seasons []Season
	for _, upload := range numbered {
		if len(seasons) == 0 || seasons[len(seasons)-1].Number != upload.Season {
			seasons = append(seasons, Season{Number: upload.Season, AirDate: upload.AirDate})
		}
		season := &seasons[len(seasons)-1]
		season.AirDate = min(season.AirDate, upload.AirDate)
		season.Count++
	}
	return seasons
}

// SeasonMode is the configured order, the one Silo gets when it names none.
func (p *Provider) SeasonMode() SeasonMode { return p.mode }

// UploadDate uses the same local day for a single episode as for its season.
func (p *Provider) UploadDate(publishedAt string) string {
	t := youtube.ParseTime(publishedAt)
	if t.IsZero() {
		return ""
	}
	return t.In(p.loc).Format(time.DateOnly)
}

// SeasonModes lists the configured order first.
func (p *Provider) SeasonModes() []SeasonMode {
	modes := []SeasonMode{p.mode}
	for _, mode := range []SeasonMode{SeasonsByYear, SingleSeason, Pinchflat} {
		if mode != p.mode {
			modes = append(modes, mode)
		}
	}
	return modes
}

// numberedIn resolves each order from the same full set of dated uploads.
func (p *Provider) numberedIn(ctx context.Context, id string, l listing, mode SeasonMode) ([]NumberedUpload, error) {
	if mode != p.mode {
		all := l.candidates()
		uploads := make([]Upload, len(all))
		for i, upload := range all {
			uploads[i] = upload.Upload
		}
		l = newListing(uploads, p.loc, mode)
	}
	numbered := l.uploads
	if mode == Pinchflat {
		var err error
		numbered, err = p.matchPinchflat(ctx, id, l)
		if err != nil {
			return nil, err
		}
	}
	if omitted := len(l.candidates()) - len(numbered); omitted > 0 {
		p.warn("youtube: some uploads have no episode because all two-digit numbers for their date are taken",
			"series", id, "order", string(mode), "omitted", omitted)
	}
	return numbered, nil
}

// Episode is one video as a Silo episode.
type Episode struct {
	VideoID  string
	Season   int
	Number   int
	Title    string
	Overview string
	AirDate  string
	// RuntimeMinutes is rounded up, so a 30-second video still has a runtime.
	RuntimeMinutes int
	StillURL       string
	// Default is the episode's season and number in the configured order,
	// set when it was asked for in another (see EpisodesIn).
	Default *EpisodeNumber
}

// EpisodeNumber is an episode's place: its season and number.
type EpisodeNumber struct {
	Season, Number int
}

// seasonUploads takes a read-only window of the ordered listing. Silo can
// request many years concurrently, each needing just its own uploads.
func seasonUploads(listing []NumberedUpload, season int) []NumberedUpload {
	if season <= 0 {
		return listing
	}
	start := sort.Search(len(listing), func(i int) bool { return listing[i].Season >= season })
	end := sort.Search(len(listing), func(i int) bool { return listing[i].Season > season })
	return listing[start:end]
}

// Episodes returns a season's episodes in the configured order. season <= 0
// returns every season.
func (p *Provider) Episodes(ctx context.Context, id string, season int) ([]Episode, error) {
	return p.EpisodesIn(ctx, id, season, p.mode)
}

// EpisodesIn returns a season's episodes in the given order. An episode
// asked for in another order than the configured one carries its place in
// that one too (Default), which Silo keeps for what keys on it.
func (p *Provider) EpisodesIn(ctx context.Context, id string, season int, mode SeasonMode) ([]Episode, error) {
	series, err := p.SeriesByID(ctx, id)
	if err != nil || series == nil {
		return nil, err
	}
	l, err := p.loadListing(ctx, series)
	if err != nil {
		return nil, err
	}
	numbered, err := p.numberedIn(ctx, series.ID, l, mode)
	if err != nil {
		return nil, err
	}
	selected := seasonUploads(numbered, season)
	var defaults map[string]EpisodeNumber
	if mode != p.mode {
		original, err := p.numberedIn(ctx, series.ID, l, p.mode)
		if err != nil {
			return nil, err
		}
		defaults = make(map[string]EpisodeNumber, len(original))
		for _, upload := range original {
			defaults[upload.VideoID] = EpisodeNumber{Season: upload.Season, Number: upload.Episode}
		}
	}
	ids := make([]string, len(selected))
	for i, upload := range selected {
		ids[i] = upload.VideoID
	}
	details, complete, err := p.episodeDetails(ctx, fmt.Sprintf("videos:%s/%s/%d", series.ID, mode, season), ids)
	if err != nil {
		return nil, err
	}
	if !complete {
		without := 0
		for _, id := range ids {
			if _, ok := details[id]; !ok {
				without++
			}
		}
		// Silo's log shows a successful answer; this says what it lacked.
		p.warn("youtube: episodes went back without their descriptions, runtimes and thumbnails, which were still being fetched when Silo's time ran out; a later refresh has them",
			"series", series.ID, "season", season, "order", string(mode), "episodes", len(ids), "without_details", without)
	}
	episodes := make([]Episode, 0, len(selected))
	for _, upload := range selected {
		episode := Episode{
			VideoID: upload.VideoID,
			Season:  upload.Season,
			Number:  upload.Episode,
			Title:   upload.Title,
			AirDate: upload.AirDate,
		}
		if number, ok := defaults[upload.VideoID]; ok {
			episode.Default = &number
		}
		if video, ok := details[upload.VideoID]; ok {
			episode.Title = video.Snippet.Title
			episode.Overview = p.EpisodeOverview(video.Snippet.Description)
			episode.RuntimeMinutes = RuntimeMinutes(video.ContentDetails.Duration)
			episode.StillURL = video.Snippet.Thumbnails.Best().URL
		}
		episodes = append(episodes, episode)
	}
	sort.SliceStable(episodes, func(i, j int) bool {
		if episodes[i].Season != episodes[j].Season {
			return episodes[i].Season < episodes[j].Season
		}
		return episodes[i].Number < episodes[j].Number
	})
	return episodes, nil
}

// RuntimeMinutes converts an ISO 8601 duration to whole minutes, rounded up
// so a 30-second video still has a runtime.
func RuntimeMinutes(iso string) int {
	d := youtube.ParseDuration(iso)
	if d <= 0 {
		return 0
	}
	return int(math.Ceil(d.Minutes()))
}

// Video returns one video's details; ok false when YouTube does not have it.
func (p *Provider) Video(ctx context.Context, id string) (youtube.Video, bool, error) {
	details, err := p.videoDetails(ctx, []string{id})
	if err != nil {
		return youtube.Video{}, false, err
	}
	video, ok := details[id]
	return video, ok, nil
}

// videoDetails fetches the videos not cached yet, 50 per call.
func (p *Provider) videoDetails(ctx context.Context, ids []string) (map[string]youtube.Video, error) {
	out, missing := p.cachedVideos(ids)
	if len(missing) == 0 {
		return out, nil
	}
	fetched, err := p.fetchVideos(ctx, missing)
	if err != nil {
		return nil, err
	}
	maps.Copy(out, fetched)
	return out, nil
}

// episodeDetails is videoDetails for a season's episodes, which can be
// thousands of videos: more calls than fit in the time Silo waits. The
// fetch runs in the background under key. When the time runs out first, the
// episodes go back with the details fetched so far, and the listing's title
// and date for the rest, which is enough to link the files; complete is then
// false, and the rest of the details are cached for the next refresh.
func (p *Provider) episodeDetails(ctx context.Context, key string, ids []string) (details map[string]youtube.Video, complete bool, err error) {
	out, missing := p.cachedVideos(ids)
	if len(missing) == 0 {
		return out, true, nil
	}
	fetched, err := p.work.do(ctx, key, func(ctx context.Context) (any, error) {
		return p.fetchVideos(ctx, missing)
	})
	if errors.Is(err, ErrStillWorking) {
		out, _ = p.cachedVideos(ids)
		return out, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	maps.Copy(out, fetched.(map[string]youtube.Video))
	return out, true, nil
}

// cachedVideos splits ids into the videos cached and the IDs that are not.
func (p *Provider) cachedVideos(ids []string) (map[string]youtube.Video, []string) {
	out := make(map[string]youtube.Video, len(ids))
	var missing []string
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, id := range ids {
		if entry, ok := p.videos[id]; ok && !now.After(entry.expires) {
			out[id] = entry.value
		} else {
			missing = append(missing, id)
		}
	}
	return out, missing
}

// videoFetchers is how many videos.list calls run at once. The details of a
// channel's videos are 50 to a call, and the calls do not depend on each
// other: a few at a time, 6,000 videos take a quarter of the time, inside
// what Silo waits for more often.
const videoFetchers = 4

// thumbnailCheckers is how many thumbnails of one call's videos are checked
// at once: one HEAD request each to i.ytimg.com, most answered by the first
// size asked for.
const thumbnailCheckers = 8

// checkThumbnails leaves out the sizes of each video's thumbnail that are
// missing, from the largest down, when a check is configured.
func (p *Provider) checkThumbnails(ctx context.Context, videos []youtube.Video) {
	if p.thumbnailCheck == nil {
		return
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, thumbnailCheckers)
	for i := range videos {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			videos[i].Snippet.Thumbnails = videos[i].Snippet.Thumbnails.Available(ctx, p.thumbnailCheck)
		}()
	}
	wg.Wait()
}

// fetchVideos looks the videos up 50 per call, a few calls at a time, caching
// each call's answer as it comes, so a fetch cut short keeps what it got.
func (p *Provider) fetchVideos(ctx context.Context, ids []string) (map[string]youtube.Video, error) {
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		out      = make(map[string]youtube.Video, len(ids))
		failed   error
		batches  = make(chan []string)
		fetchers = min(videoFetchers, (len(ids)+videoBatch-1)/videoBatch)
	)
	for range fetchers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for batch := range batches {
				videos, err := p.yt.Videos(ctx, batch)
				if err != nil {
					mu.Lock()
					if failed == nil {
						failed = err
					}
					mu.Unlock()
					cancel() // the calls under way stop; the rest are not made
					continue
				}
				p.checkThumbnails(ctx, videos)
				now := p.now()
				p.mu.Lock()
				for _, video := range videos {
					put(p.videos, video.ID, video, now, now.Add(detailTTL), maxCachedVideos)
				}
				p.mu.Unlock()
				mu.Lock()
				for _, video := range videos {
					out[video.ID] = video
				}
				mu.Unlock()
			}
		}()
	}
send:
	for batch := range slices.Chunk(ids, videoBatch) {
		select {
		case batches <- batch:
		case <-ctx.Done():
			break send
		}
	}
	close(batches)
	wg.Wait()
	if failed == nil {
		failed = parent.Err()
	}
	return out, failed
}
