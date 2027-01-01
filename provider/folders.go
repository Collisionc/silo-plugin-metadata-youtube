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
	// Last observed directory identities let a later series refresh
	// distinguish a rename from another library on a different disk.
	identities map[string]os.FileInfo
	// Merge only newly reported paths into the store. Another process may
	// already have replaced an old path in the cached set.
	pending []string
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
	if !slices.Contains(known.pending, folder) {
		known.pending = append(slices.Clone(known.pending), folder)
	}
	p.folders[id] = known
}

// foldersOf returns the folders with a series' files: none if Silo never
// named one, and ErrFilesUnread if that cannot be told.
func (p *Provider) foldersOf(ctx context.Context, id string) ([]string, error) {
	p.mu.Lock()
	known := p.folders[id]
	p.mu.Unlock()
	if len(known.folders) > 0 && len(known.pending) == 0 && p.now().Sub(known.checked) < foldersTTL {
		return known.folders, nil
	}
	// Silo asks for a series' seasons side by side: one of them asks the store.
	for {
		folders, err := p.work.do(ctx, "folders:"+id, func(ctx context.Context) (any, error) {
			return p.syncFolders(ctx, id)
		})
		if err != nil {
			return nil, err
		}
		// A second library may have joined after the write started.
		p.mu.Lock()
		pending := len(p.folders[id].pending)
		p.mu.Unlock()
		if pending == 0 {
			return folders.([]string), nil
		}
	}
}

// syncFolders stores the folders named since the last time, or reads the
// stored ones.
func (p *Provider) syncFolders(ctx context.Context, id string) ([]string, error) {
	p.mu.Lock()
	known := p.folders[id]
	p.mu.Unlock()

	var folders []string
	switch {
	case len(known.pending) > 0:
		merge := func(kept []string) []string {
			folders = mergeFolders(kept, known)
			return folders
		}
		if p.folderStore == nil {
			merge(known.folders)
		} else if err := p.folderStore.UpdateFolders(ctx, id, merge); err != nil {
			// Keep the pending update for the next attempt. Returning local
			// results now could reverse them on a pathless lookup after restart.
			return nil, fmt.Errorf("%w: saving series folders: %w", ErrFilesUnread, err)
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

	identities := make(map[string]os.FileInfo, len(folders))
	for _, folder := range folders {
		info, err := folderIdentity(folder)
		if err != nil {
			// Keep the last confirmed identities, including the absent one.
			return nil, fmt.Errorf("%w: %w", ErrFilesUnread, err)
		}
		identities[folder] = info
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	// A series lookup can have named another folder meanwhile.
	pending := p.folders[id].pending[len(known.pending):]
	p.folders[id] = seriesFolders{folders: folders, identities: identities, pending: pending, checked: p.now()}
	return folders, nil
}

// Stat the open directory. On Windows os.Stat can defer looking up the
// file ID until os.SameFile, when the original path may have disappeared.
func folderIdentity(path string) (os.FileInfo, error) {
	dir, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return dir.Stat()
}

// A missing folder can be an offline mount. Replace it in the original
// priority order only when the new path is the very same directory.
func mergeFolders(kept []string, known seriesFolders) []string {
	folders := slices.Clone(kept)
	for _, path := range known.pending {
		if slices.Contains(folders, path) {
			continue
		}
		if current, err := os.Stat(path); err == nil {
			for i, old := range folders {
				if original := known.identities[old]; original != nil && os.SameFile(original, current) {
					if _, err := os.Stat(old); errors.Is(err, fs.ErrNotExist) {
						folders[i] = path
						break
					}
				}
			}
		}
		if !slices.Contains(folders, path) {
			folders = append(folders, path)
		}
	}
	return folders
}
