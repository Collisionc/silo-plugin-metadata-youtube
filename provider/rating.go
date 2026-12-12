package provider

import (
	"context"

	"github.com/collisionc/silo-plugin-metadata-youtube/youtube"
)

// YouTube rates nothing the way TV and film are rated. What it has is a
// channel's or video's audience setting, made for kids or not, and an age
// restriction on single videos. Silo hides a title without a rating from a
// profile with a rating ceiling, such as a child's, unless an administrator
// allows unrated titles for every library; so the plugin turns what YouTube
// has into a US TV rating, which Silo's ceilings understand.
const (
	// KidsRating is the rating of what YouTube says is made for kids.
	KidsRating = "TV-Y"
	// AgeRestrictedRating is the rating of a video YouTube shows only to
	// signed-in adults.
	AgeRestrictedRating = "TV-MA"
)

// otherRatings are the ratings an administrator can give what is not made
// for kids. Nothing is said about such a channel's audience, so none is the
// default: it keeps Silo's own rule for unrated titles.
var otherRatings = map[string]bool{"TV-G": true, "TV-PG": true, "TV-14": true, "TV-MA": true}

// ParseOtherRating reads the configured rating of what is not made for kids;
// "" for none, "none" or an unknown value.
func ParseOtherRating(value string) string {
	if otherRatings[value] {
		return value
	}
	return ""
}

// ContentRating is a series' rating: KidsRating for a channel made for kids,
// else the configured rating of other channels. A playlist takes its owner's
// audience setting, one lookup the first time (1 quota unit, then cached for
// six hours); a playlist without an owner, a mix, has none and counts as not
// made for kids.
func (p *Provider) ContentRating(ctx context.Context, series *Series) (string, error) {
	kids := series.MadeForKids
	if series.Kind == youtube.RefPlaylist && youtube.IsChannelID(series.ChannelID) && series.ChannelID != series.ID {
		owner, err := p.SeriesByID(ctx, series.ChannelID)
		if err != nil {
			return "", err
		}
		kids = owner != nil && owner.MadeForKids
	}
	if kids {
		return KidsRating, nil
	}
	return p.otherRating, nil
}

// videoRating is a video's rating as a movie: AgeRestrictedRating when
// YouTube restricts it to adults, KidsRating when it is made for kids, else
// the configured rating of other videos.
func (p *Provider) videoRating(video youtube.Video) string {
	switch {
	case video.AgeRestricted():
		return AgeRestrictedRating
	case video.Status.MadeForKids:
		return KidsRating
	}
	return p.otherRating
}
