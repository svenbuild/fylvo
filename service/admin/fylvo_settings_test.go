package admin

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// A save with several settings checks each of them, not just one picked by chance.
func TestEverySettingOfASaveIsChecked(t *testing.T) {
	e := newInviteEnv(t)
	for range 30 {
		_, err := (&SetSettingService{Settings: map[string]string{
			"siteURL":      "https://fylvo.test",
			"mime_mapping": "{broken",
		}}).SetSetting(e.request())
		require.Error(t, err)
	}
}

// The reload steps of a save, for the same reason. Settings that share a step run it once.
func TestEveryReloadStepOfASaveRuns(t *testing.T) {
	steps := reloadSteps(map[string]string{
		"smtpHost": "", "smtpPort": "", "mime_mapping": "", "fts_tika_exts": "", "siteName": "",
	})
	require.Len(t, steps, 3)

	// The search engine starts once, not once per setting that touches it.
	steps = reloadSteps(map[string]string{"fts_index_type": "", "fts_meilisearch_endpoint": "", "fts_tika_exts": ""})
	require.Len(t, steps, 1)
}
