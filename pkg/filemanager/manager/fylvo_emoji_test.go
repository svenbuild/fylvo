package manager

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/stretchr/testify/require"
)

// Only the emojis of the admin's list are accepted as a folder icon.
func TestEmojiOfTheList(t *testing.T) {
	e := newStaleEnv(t)
	m := NewFileManager(e.dep, e.reload(e.owner)).(*manager)
	check := validators[customizeMetadataSuffix][emojiIconMetadataKey]
	presets := map[string][]string{}
	require.NoError(t, json.Unmarshal([]byte(m.settings.EmojiPresets(e.ctx)), &presets))
	require.NotEmpty(t, presets)
	for _, emojis := range presets {
		require.NoError(t, check(e.ctx, m, &fs.MetadataPatch{Value: emojis[0]}))
	}
	require.Error(t, check(e.ctx, m, &fs.MetadataPatch{Value: "x"}))

	// Several people at once: a map shared between the requests ended the server.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				_ = check(e.ctx, m, &fs.MetadataPatch{Value: "x"})
			}
		})
	}
	wg.Wait()
	require.NoError(t, check(e.ctx, m, &fs.MetadataPatch{Value: "x", Remove: true}))
}
