package provider

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// A channel's keywords are what its owner typed for YouTube's search, and
// many are noise to a library: the channel's own name, "youtube", "video",
// "subscribe", hashtags, links, numbers, misspellings kept to catch
// searches, and lists of fifty. Silo puts a series' keywords in its search
// index and smart collections, so the plugin keeps only a few that say what
// the channel is about.
const (
	// maxKeywords is the most a series gets: the first ones the owner listed,
	// who tends to list what matters first.
	maxKeywords = 10
	// A keyword is 3 to 30 characters and at most 3 words: longer ones are
	// sentences or lists run together.
	minKeywordLen   = 3
	maxKeywordLen   = 30
	maxKeywordWords = 3
)

// noiseKeywords say nothing about a channel that its being a YouTube
// channel does not.
var noiseKeywords = map[string]bool{
	"youtube": true, "youtuber": true, "youtube channel": true, "channel": true,
	"video": true, "videos": true, "new video": true, "vlog": true, "vlogs": true,
	"subscribe": true, "like": true, "comment": true, "share": true, "viral": true,
	"trending": true, "shorts": true, "short": true, "youtube shorts": true,
	"funny": true, "best": true, "top": true, "new": true, "official": true,
	"hd": true, "4k": true, "1080p": true, "fyp": true, "foryou": true,
}

// channelKeywords picks the keywords worth keeping from a channel's own
// list: in its order, without the noise above, the channel's name (or a
// keyword the name holds), anything with a link, an @ or a #, a keyword of
// digits alone, or one too short or too long, and without a keyword that
// repeats another in other letters case.
func channelKeywords(raw, channelTitle string) []string {
	title := compact(channelTitle)
	seen := make(map[string]bool)
	var out []string
	for _, keyword := range splitKeywords(raw) {
		if len(out) == maxKeywords {
			break
		}
		keyword = strings.Join(strings.Fields(keyword), " ")
		key := strings.ToLower(keyword)
		n := utf8.RuneCountInString(keyword)
		switch {
		case n < minKeywordLen, n > maxKeywordLen,
			len(strings.Fields(keyword)) > maxKeywordWords,
			noiseKeywords[key], seen[key],
			strings.ContainsAny(keyword, "@#/:"), strings.Contains(key, "www."),
			!strings.ContainsFunc(keyword, unicode.IsLetter):
			continue
		}
		if c := compact(keyword); title != "" && (c == title || strings.Contains(title, c)) {
			continue
		}
		seen[key] = true
		out = append(out, keyword)
	}
	return out
}

// splitKeywords reads YouTube's keywords field: words separated by spaces
// (or commas, which some owners type), a phrase in double quotes.
func splitKeywords(raw string) []string {
	var out []string
	var b strings.Builder
	quoted := false
	flush := func() {
		if b.Len() > 0 {
			out = append(out, b.String())
			b.Reset()
		}
	}
	for _, r := range raw {
		switch {
		case r == '"':
			flush()
			quoted = !quoted
		case !quoted && (unicode.IsSpace(r) || r == ','):
			flush()
		default:
			b.WriteRune(r)
		}
	}
	flush()
	return out
}
