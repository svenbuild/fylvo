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
	// An existing installation still has templates in these languages.
	removed := []string{"ar-AR", "ja-JP", "ko-KR", "zh-CN", "zh-TW", "ru-RU"}
	var old []setting.EmailTemplate
	for _, language := range append(removed, "en-US", "de-DE") {
		old = append(old, setting.EmailTemplate{Language: language})
	}

	settings := setting.NewProvider(setting.NewDbDefaultStore(nil))
	for _, templates := range [][]setting.EmailTemplate{settings.ResetEmailTemplate(t.Context()), settings.ActivationEmailTemplate(t.Context()), old} {
		language := func(chosen string) string {
			return selectTemplate(templates, &ent.User{Settings: &types.UserSetting{Language: chosen}}).Language
		}

		for _, removed := range removed {
			require.Equal(t, "en-US", language(removed))
		}
		require.Equal(t, "de-DE", language("de-DE"))
	}
}
