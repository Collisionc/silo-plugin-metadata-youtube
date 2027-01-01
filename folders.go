package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"time"

	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/runtime"
)

// instanceState is the part of Silo's RuntimeHost that keeps a plugin's own
// state (*runtimehost.Client). Silo stores it with the installation, shares
// it between its API servers, and keeps it when the plugin is updated.
type instanceState interface {
	ReadInstanceState(ctx context.Context, key string) ([]byte, bool, error)
	UpdateInstanceState(ctx context.Context, key string, update func(current []byte, found bool) ([]byte, error)) error
}

// hostState returns Silo's store; nil while Silo has not connected it.
// Replaced by tests.
var hostState = func() instanceState {
	if host := runtime.Host(); host != nil {
		return host
	}
	return nil
}

const (
	// folderKeys is how many keys the series are spread over. Silo allows an
	// installation 256 keys of 256 KiB each: a key per series would run out
	// of keys, and one key for all of them out of room.
	folderKeys = 64
	// folderTimeout bounds one call to Silo's store.
	folderTimeout = 5 * time.Second
)

var errNoHostState = errors.New("youtube: Silo has not connected the plugin's state store")

// folderStore is the provider.FolderStore in Silo's instance state. Each key
// holds a JSON object of series IDs and their folders.
type folderStore struct{}

func folderKey(id string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	return fmt.Sprintf("series-folders/%02x", h.Sum32()%folderKeys)
}

func (folderStore) Folders(ctx context.Context, id string) ([]string, error) {
	state := hostState()
	if state == nil {
		return nil, errNoHostState
	}
	ctx, cancel := context.WithTimeout(ctx, folderTimeout)
	defer cancel()
	data, found, err := state.ReadInstanceState(ctx, folderKey(id))
	if err != nil || !found {
		return nil, err
	}
	var series map[string][]string
	if err := json.Unmarshal(data, &series); err != nil {
		return nil, fmt.Errorf("youtube: the stored folders are not readable: %w", err)
	}
	return series[id], nil
}

func (s folderStore) UpdateFolders(ctx context.Context, id string, update func(kept []string) []string) error {
	// Nearly every refresh names the folder that is stored already.
	if kept, err := s.Folders(ctx, id); err == nil && slices.Equal(update(kept), kept) {
		return nil
	}
	state := hostState()
	if state == nil {
		return errNoHostState
	}
	ctx, cancel := context.WithTimeout(ctx, folderTimeout)
	defer cancel()
	return state.UpdateInstanceState(ctx, folderKey(id), func(current []byte, found bool) ([]byte, error) {
		var series map[string][]string
		if found {
			// What is not readable is replaced: the next refresh of each
			// series names its folder again.
			_ = json.Unmarshal(current, &series)
		}
		if series == nil {
			series = make(map[string][]string)
		}
		series[id] = update(series[id])
		return json.Marshal(series)
	})
}
