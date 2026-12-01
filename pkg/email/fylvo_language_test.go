package email

import (
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/stretchr/testify/require"
)

// Fylvo: the account of a user may still have a language that was removed.
func TestRemovedLanguageGetsEnglishMails(t *testing.T) {
	settings := setting.NewProvider(setting.NewDbDefaultStore(nil))
	for _, templates := range [][]setting.EmailTemplate{settings.ResetEmailTemplate(t.Context()), settings.ActivationEmailTemplate(t.Context())} {
		language := func(chosen string) string {
			return selectTemplate(templates, &ent.User{Settings: &types.UserSetting{Language: chosen}}).Language
		}

		for _, removed := range []string{"ar-AR", "ja-JP", "ko-KR", "zh-CN", "zh-TW", "ru-RU"} {
			require.Equal(t, "en-US", language(removed))
		}
		require.Equal(t, "de-DE", language("de-DE"))
	}
}
