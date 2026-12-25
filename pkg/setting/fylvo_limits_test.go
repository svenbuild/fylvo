package setting

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// The limits are read under the names the admin area saves them with.
func TestSizeLimitsOfTheAdminAreaCount(t *testing.T) {
	saved := map[string]string{
		"media_meta_music_size_local":  "1",
		"media_exif_music_size_remote": "2",
		"fts_tika_max_file_size":       "3",
	}
	p := &settingProvider{adapterChain: fixedSettings(saved)}

	local, remote := p.MediaMetaMusicSizeLimit(context.Background())
	require.EqualValues(t, 1, local)
	require.EqualValues(t, 2, remote)
	require.EqualValues(t, 3, p.FTSTikaExtractor(context.Background()).MaxFileSize)
}

type fixedSettings map[string]string

func (f fixedSettings) Get(_ context.Context, name string, defaultVal any) any {
	if v, ok := f[name]; ok {
		return v
	}
	return defaultVal
}
