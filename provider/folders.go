package provider

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ErrFilesUnread says a series' files could not be looked at, so the numbers
// in their names are unknown. Numbers guessed from YouTube's listing could
// put one video's details on another's file. Silo keeps the episodes it has
// when a lookup fails, and asks again later.
var ErrFilesUnread = errors.New("youtube: the series' files could not be read, so its episodes are left as they are")

// foldersTTL is how long a series' folders are used before the store is asked
// again: another of Silo's API servers can have learned of a new one.
const foldersTTL = 10 * time.Minute

// FolderStore keeps the folders of each series for the plugin's next process.
// Silo names a file with a series' lookup only. It also refreshes one season
// or episode, which names none, and by then it can have stopped the plugin
// and started it again.
type FolderStore interface {
	// Folders returns the folders kept for a series, none if there are none.
	Folders(ctx context.Context, id string) ([]string, error)
	// UpdateFolders keeps what update makes of the folders kept so far.
	// update can run more than once.
	UpdateFolders(ctx context.Context, id string, update func(kept []string) []string) error
}

// WithFolderStore keeps the series' folders in store. Without one they are
// known only while the Provider lives.
func WithFolderStore(store FolderStore) Option {
	return func(p *Provider) { p.folderStore = store }
}

// seriesFolders are the folders with a series' files, in the order Silo named
// them: a channel can be in two libraries.
type seriesFolders struct {
	folders []string
	// unsaved is set when a series lookup named a folder since they were
	// last stored.
	unsaved bool
	// checked is when they were last read from the store or written to it.
	checked time.Time
}

var anySeason = regexp.MustCompile("(?i)^season +[0-9]+$")

// seriesFolder is the folder of the series that a file is in; "" if the path
// does not tell.
func seriesFolder(path string) string {
	if !filepath.IsAbs(path) {
		return ""
	}
	folder := filepath.Dir(path)
	if anySeason.MatchString(filepath.Base(folder)) {
		folder = filepath.Dir(folder)
	}
	if folder == filepath.Dir(folder) {
		return "" // the root of the file system
	}
	return folder
}

// RememberSeriesFile notes the folder of the file Silo sent with a series'
// lookup. It is stored when a Pinchflat order first needs it (foldersOf), so
// a library in another order costs nothing.
func (p *Provider) RememberSeriesFile(id, path string) {
	folder := seriesFolder(path)
	if folder == "" {
		return
	}
	id = strings.TrimSpace(id)
	p.mu.Lock()
	defer p.mu.Unlock()
	known := p.folders[id]
	if !slices.Contains(known.folders, folder) {
		known.folders = append(slices.Clone(known.folders), folder)
	}
	known.unsaved = true
	p.folders[id] = known
}

// foldersOf returns the folders with a series' files: none if Silo never
// named one, and ErrFilesUnread if that cannot be told.
func (p *Provider) foldersOf(ctx context.Context, id string) ([]string, error) {
	p.mu.Lock()
	known := p.folders[id]
	p.mu.Unlock()
	if len(known.folders) > 0 && !known.unsaved && p.now().Sub(known.checked) < foldersTTL {
		return known.folders, nil
	}
	// Silo asks for a series' seasons side by side: one of them asks the store.
	folders, err := p.work.do(ctx, "folders:"+id, func(ctx context.Context) (any, error) {
		return p.syncFolders(ctx, id)
	})
	if err != nil {
		return nil, err
	}
	return folders.([]string), nil
}

// syncFolders stores the folders named since the last time, or reads the
// stored ones.
func (p *Provider) syncFolders(ctx context.Context, id string) ([]string, error) {
	p.mu.Lock()
	known := p.folders[id]
	p.mu.Unlock()

	var folders []string
	switch {
	case known.unsaved:
		merge := func(kept []string) []string {
			folders = mergeFolders(kept, known.folders)
			return folders
		}
		if p.folderStore == nil {
			merge(nil)
		} else if err := p.folderStore.UpdateFolders(ctx, id, merge); err != nil {
			p.warn("youtube: a series' folder could not be stored; until it is, a refresh of one season fails once the plugin has restarted",
				"series", id, "error", err)
			return mergeFolders(nil, known.folders), nil
		}
	case p.folderStore == nil:
		return known.folders, nil
	default:
		var err error
		if folders, err = p.folderStore.Folders(ctx, id); err != nil {
			if len(known.folders) > 0 {
				return known.folders, nil
			}
			return nil, fmt.Errorf("%w: %w", ErrFilesUnread, err)
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	// A series lookup can have named another folder meanwhile.
	if slices.Equal(p.folders[id].folders, known.folders) {
		p.folders[id] = seriesFolders{folders: folders, checked: p.now()}
	}
	return folders, nil
}

// mergeFolders adds the named folders to the kept ones, whose order decides
// between two that disagree. A folder that is gone, as after a rename, is
// dropped once a named one is there; when none is, the disk may be away.
func mergeFolders(kept, named []string) []string {
	folders := slices.Clone(kept)
	there := false
	for _, folder := range named {
		if !slices.Contains(folders, folder) {
			folders = append(folders, folder)
		}
		info, err := os.Stat(folder)
		there = there || (err == nil && info.IsDir())
	}
	if there {
		folders = slices.DeleteFunc(folders, func(folder string) bool {
			_, err := os.Stat(folder)
			return errors.Is(err, fs.ErrNotExist)
		})
	}
	return folders
}
