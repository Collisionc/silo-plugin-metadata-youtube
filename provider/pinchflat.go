package provider

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/collisionc/silo-plugin-metadata-youtube/youtube"
)

var (
	pinchflatSeason = regexp.MustCompile("(?i)^season +[0-9]{4}$")
	pinchflatName   = regexp.MustCompile("(?i)^s([0-9]{4})e([0-9]{5,6})(?: *- *(.*))?$")
)

// pinchflatFile is a video file as its name numbers it, with the video its
// NFO names, if it has a usable one.
type pinchflatFile struct {
	EpisodeNumber
	title   string
	videoID string
}

// pinchflatVideo reads a video file's name; stem is "" for any other file.
func pinchflatVideo(name string) (stem string, file pinchflatFile) {
	ext := filepath.Ext(name)
	switch strings.ToLower(ext) {
	case ".mp4", ".mkv", ".webm", ".mov", ".m4v", ".avi", ".ts", ".m2ts", ".flv", ".mpg", ".mpeg":
	default:
		return "", file
	}
	stem = strings.TrimSuffix(name, ext)
	m := pinchflatName.FindStringSubmatch(stem)
	if m == nil {
		return "", file
	}
	file.Season, _ = strconv.Atoi(m[1])
	file.Number, _ = strconv.Atoi(m[2])
	file.title = compact(m[3])
	return stem, file
}

// PinchflatVideoID handles an individual episode lookup that supplies the
// file instead of a video ID. It needs only the adjacent NFO.
func (p *Provider) PinchflatVideoID(path string) string {
	if p.mode != Pinchflat || !filepath.IsAbs(path) {
		return ""
	}
	stem, file := pinchflatVideo(filepath.Base(path))
	if stem == "" {
		return ""
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return ""
	}
	defer root.Close()
	id, _ := p.nfoVideoID(root, stem+".nfo", file.EpisodeNumber)
	return id
}

// matchPinchflat gives a series' uploads the numbers its files have. listing
// is the whole listing in Pinchflat order, which is cached and stays as it
// is. Without a folder to look in, the listing's own numbers stand.
func (p *Provider) matchPinchflat(ctx context.Context, id string, listing []NumberedUpload) ([]NumberedUpload, error) {
	folders, err := p.foldersOf(ctx, id)
	if err != nil || len(folders) == 0 {
		return listing, err
	}
	var files []pinchflatFile
	for _, folder := range folders {
		found, err := p.pinchflatFiles(ctx, folder)
		switch {
		case errors.Is(err, ErrStillWorking):
			return nil, fmt.Errorf("%w (reading the files of %s)", ErrStillWorking, id)
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case err != nil:
			return nil, fmt.Errorf("%w: %w", ErrFilesUnread, err)
		}
		files = append(files, onOtherDays(files, found)...)
	}
	return numberByFiles(listing, files), nil
}

// day is the year and MMDD a number stands for.
func (n EpisodeNumber) day() EpisodeNumber { return EpisodeNumber{n.Season, n.Number / 100} }

// onOtherDays returns the found files of the days that files has none of. Two
// folders of one channel can number a day differently, and Silo does not say
// which it asks about: the first folder with files of a day decides it.
func onOtherDays(files, found []pinchflatFile) []pinchflatFile {
	taken := make(map[EpisodeNumber]bool)
	for _, file := range files {
		taken[file.day()] = true
	}
	return slices.DeleteFunc(found, func(file pinchflatFile) bool { return taken[file.day()] })
}

// numberByFiles numbers uploads as their files are numbered. The YouTube IDs
// go first, on any date: a premiere's or stream's upload date can differ from
// the date YouTube published it. Then titles that only one upload of the
// file's date has. The other uploads take the numbers of their date that are
// left, in the order Pinchflat discovers videos.
func numberByFiles(listing []NumberedUpload, files []pinchflatFile) []NumberedUpload {
	listed := make(map[string]EpisodeNumber, len(listing))
	type titleOnDay struct {
		day   EpisodeNumber
		title string
	}
	titles := make(map[titleOnDay]string)
	for _, upload := range listing {
		day := EpisodeNumber{upload.Season, upload.Episode}.day()
		listed[upload.VideoID] = day
		if title := compact(upload.Title); title != "" {
			key := titleOnDay{day, title}
			if _, found := titles[key]; found {
				titles[key] = "" // two videos with this title
			} else {
				titles[key] = upload.VideoID
			}
		}
	}

	assigned := make(map[string]EpisodeNumber)
	reserved := make(map[EpisodeNumber]bool)
	// assign binds videos to the numbers their files claim. Nothing in it may
	// depend on the order of the files or of a map.
	assign := func(claims map[EpisodeNumber]string) {
		bound := make(map[string]EpisodeNumber)
		for number, id := range claims {
			day, known := listed[id]
			if _, done := assigned[id]; !known || done {
				continue
			}
			// A video downloaded twice keeps one of its files: one on the
			// date YouTube has, else the lowest number.
			old, twice := bound[id]
			if !twice || better(number, old, day) {
				bound[id] = number
			}
		}
		for id, number := range bound {
			assigned[id] = number
			reserved[number] = true
		}
	}
	// Two files that give one number to different videos settle nothing.
	claim := func(claims map[EpisodeNumber]string, number EpisodeNumber, id string) {
		if other, found := claims[number]; found && other != id {
			id = ""
		}
		claims[number] = id
	}

	byID := make(map[EpisodeNumber]string)
	for _, file := range files {
		if file.videoID != "" {
			claim(byID, file.EpisodeNumber, file.videoID)
			// A private or deleted video's NFO still owns its number.
			reserved[file.EpisodeNumber] = true
		}
	}
	assign(byID)
	byTitle := make(map[EpisodeNumber]string)
	for _, file := range files {
		if file.videoID != "" || reserved[file.EpisodeNumber] {
			continue
		}
		id := titles[titleOnDay{file.day(), file.title}]
		if _, done := assigned[id]; id != "" && !done {
			claim(byTitle, file.EpisodeNumber, id)
		}
	}
	assign(byTitle)

	out := make([]NumberedUpload, 0, len(listing))
	for len(listing) > 0 {
		end := 1
		for end < len(listing) && listing[end].AirDate == listing[0].AirDate {
			end++
		}
		out = append(out, numberDay(listing[:end], assigned, reserved)...)
		listing = listing[end:]
	}
	slices.SortFunc(out, func(a, b NumberedUpload) int {
		if a.Season != b.Season {
			return a.Season - b.Season
		}
		return a.Episode - b.Episode
	})
	return out
}

func better(a, b, day EpisodeNumber) bool {
	if onDay := a.day() == day; onDay != (b.day() == day) {
		return onDay
	}
	return a.Season < b.Season || (a.Season == b.Season && a.Number < b.Number)
}

// numberDay numbers the uploads of one date, which come in episode order:
// those with a file as assigned, the rest from what is not reserved. An
// upload for which the date has no number left is dropped.
func numberDay(day []NumberedUpload, assigned map[string]EpisodeNumber, reserved map[EpisodeNumber]bool) []NumberedUpload {
	day = slices.Clone(day)
	next, step := 0, 1
	if day[0].PlaylistPosition == 0 {
		slices.Reverse(day) // newest first on channels
		next, step = maxDailyIndex, -1
	}
	out := day[:0]
	for _, upload := range day {
		if number, ok := assigned[upload.VideoID]; ok {
			upload.Season, upload.Episode = number.Season, number.Number
			out = append(out, upload)
			continue
		}
		first := upload.Episode / 100 * 100
		for next >= 0 && next <= maxDailyIndex && reserved[EpisodeNumber{upload.Season, first + next}] {
			next += step
		}
		if next < 0 || next > maxDailyIndex {
			continue
		}
		upload.Episode = first + next
		next += step
		out = append(out, upload)
	}
	return out
}

// pinchflatFiles reads a series' folder and its Season YYYY folders. Only
// videos count. A leftover NFO, thumbnail or subtitle must not reserve a
// number for a removed file. Silo's requests for several seasons share one
// reading, which goes on when their time runs out.
func (p *Provider) pinchflatFiles(ctx context.Context, folder string) ([]pinchflatFile, error) {
	files, err := p.work.do(ctx, "files:"+folder, func(ctx context.Context) (any, error) {
		return p.readPinchflatFiles(ctx, folder)
	})
	if err != nil {
		return nil, err
	}
	return slices.Clone(files.([]pinchflatFile)), nil
}

func (p *Provider) readPinchflatFiles(ctx context.Context, folder string) ([]pinchflatFile, error) {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var files []pinchflatFile
	nfoOf := make(map[int]string) // the path of a file's NFO, by its index
	add := func(dir string, entries []fs.DirEntry) {
		nfos := make(map[string]string)
		for _, entry := range entries {
			name := entry.Name()
			if ext := filepath.Ext(name); strings.EqualFold(ext, ".nfo") && entry.Type().IsRegular() {
				nfos[strings.TrimSuffix(name, ext)] = name
			}
		}
		for _, entry := range entries {
			stem, file := pinchflatVideo(entry.Name())
			if stem == "" || !entry.Type().IsRegular() {
				continue
			}
			if nfo := nfos[stem]; nfo != "" {
				nfoOf[len(files)] = filepath.Join(dir, nfo)
			}
			files = append(files, file)
		}
	}

	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	add(".", entries)
	for _, entry := range entries {
		if !entry.IsDir() || !pinchflatSeason.MatchString(entry.Name()) {
			continue
		}
		season, err := fs.ReadDir(root.FS(), entry.Name())
		if errors.Is(err, fs.ErrNotExist) {
			continue // removed just now
		}
		if err != nil {
			return nil, err
		}
		add(entry.Name(), season)
	}

	var (
		next     atomic.Int64
		readers  sync.WaitGroup
		mu       sync.Mutex
		unread   int
		firstErr error
	)
	for range nfoReaders {
		readers.Go(func() {
			for ctx.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= len(files) {
					return
				}
				name, ok := nfoOf[i]
				if !ok {
					continue
				}
				id, err := p.nfoVideoID(root, name, files[i].EpisodeNumber)
				files[i].videoID = id
				if err != nil {
					mu.Lock()
					if unread++; firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
				}
			}
		})
	}
	readers.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if unread > 0 {
		p.warn("youtube: NFO files could not be read; their videos are matched by title instead",
			"folder", folder, "files", unread, "error", firstErr)
	}
	return files, nil
}

// nfoReaders is how many NFOs are read at once. A channel has thousands, and
// on a network disk each takes milliseconds, nearly all of it waiting.
const nfoReaders = 16

// nfoRecord is what an NFO said when it had this size and time.
type nfoRecord struct {
	size     int64
	modified time.Time
	videoID  string
	number   EpisodeNumber
}

// nfoSettled is how old a file must be for its time to show a later change: a
// file system can give two writes in quick succession the same time.
const nfoSettled = 2 * time.Second

// nfoVideoID returns the YouTube ID in an episode's NFO. Unrelated IDs,
// broken XML and stale sidecars whose numbers disagree with the actual file
// name have none; err says only that a file could not be read. An NFO is
// parsed again only once it has changed: a channel has thousands.
func (p *Provider) nfoVideoID(root *os.Root, name string, number EpisodeNumber) (string, error) {
	const limit = 256 << 10
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return "", nil
	}
	key := filepath.Join(root.Name(), name)
	p.mu.Lock()
	known, ok := p.nfos[key]
	p.mu.Unlock()
	record := known.value
	if !ok || record.size != info.Size() || !record.modified.Equal(info.ModTime()) {
		f, err := root.Open(name)
		if err != nil {
			return "", err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, limit))
		if err != nil {
			return "", err
		}
		record = nfoRecord{size: info.Size(), modified: info.ModTime()}
		record.videoID, record.number = parseNFO(data)
		if time.Since(info.ModTime()) > nfoSettled {
			now := p.now()
			p.mu.Lock()
			put(p.nfos, key, record, now, now.Add(detailTTL), maxCachedNFOs)
			p.mu.Unlock()
		}
	}
	if (record.number.Season != 0 && record.number.Season != number.Season) ||
		(record.number.Number != 0 && record.number.Number != number.Number) {
		return "", nil
	}
	return record.videoID, nil
}

// parseNFO reads an episode's YouTube ID and the numbers the NFO gives it,
// zero for none.
func parseNFO(data []byte) (string, EpisodeNumber) {
	var nfo struct {
		XMLName xml.Name `xml:"episodedetails"`
		Season  int      `xml:"season"`
		Episode int      `xml:"episode"`
		IDs     []struct {
			Type  string `xml:"type,attr"`
			Value string `xml:",chardata"`
		} `xml:"uniqueid"`
	}
	// Pinchflat copies a video's description as it is, and one character that
	// XML forbids would make the decoder refuse the ID too.
	text := strings.Map(xmlRune, string(data))
	if err := xml.NewDecoder(strings.NewReader(text)).Decode(&nfo); err != nil {
		return "", EpisodeNumber{}
	}
	var id string
	for _, field := range nfo.IDs {
		if strings.EqualFold(field.Type, "youtube") {
			value := strings.TrimSpace(field.Value)
			if !youtube.IsVideoID(value) || (id != "" && id != value) {
				return "", EpisodeNumber{}
			}
			id = value
		}
	}
	return id, EpisodeNumber{nfo.Season, nfo.Episode}
}

// xmlRune drops the characters XML 1.0 has no place for.
func xmlRune(r rune) rune {
	switch {
	case r == '\t', r == '\n', r == '\r',
		r >= 0x20 && r <= 0xD7FF, r >= 0xE000 && r <= 0xFFFD, r >= 0x10000:
		return r
	}
	return -1
}
