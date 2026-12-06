package inventory

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/setting"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/cache"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
)

// removeMailLanguages drops the mail templates of the languages Fylvo no longer has. Earlier
// installations have them in the database, and the first template is the one an account without
// a language gets. Runs on every start; a list with nothing else in it stays as it is.
func removeMailLanguages(l logging.Logger, client *ent.Client, kv cache.Driver, ctx context.Context) error {
	for _, name := range []string{"mail_activation_template", "mail_reset_template"} {
		stored, err := client.Setting.Query().Where(setting.Name(name)).Only(ctx)
		if err != nil {
			if ent.IsNotFound(err) {
				continue
			}
			return fmt.Errorf("failed to read %s: %w", name, err)
		}

		var templates []map[string]any
		if err := json.Unmarshal([]byte(stored.Value), &templates); err != nil {
			continue // not ours to repair
		}
		kept := templates[:0:0]
		for _, t := range templates {
			if language, _ := t["language"].(string); !types.RemovedLanguage(language) {
				kept = append(kept, t)
			}
		}
		if len(kept) == len(templates) || len(kept) == 0 {
			continue
		}

		value, err := json.Marshal(kept)
		if err != nil {
			return fmt.Errorf("failed to write %s: %w", name, err)
		}
		if err := client.Setting.UpdateOne(stored).SetValue(string(value)).Exec(ctx); err != nil {
			return fmt.Errorf("failed to update %s: %w", name, err)
		}
		if err := kv.Delete("setting_", name); err != nil {
			return fmt.Errorf("failed to forget the cached %s: %w", name, err)
		}
		l.Info("Removed %d mail templates of languages Fylvo no longer has from %s.", len(templates)-len(kept), name)
	}
	return nil
}
