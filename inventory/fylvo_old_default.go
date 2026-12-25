package inventory

import (
	"context"
	"fmt"
	"os"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/schema"
	"github.com/cloudreve/Cloudreve/v4/ent/setting"
	"github.com/cloudreve/Cloudreve/v4/pkg/cache"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
)

// Fylvo: other devices hear of a change after 1 second without another one, not after the 5 of
// Cloudreve.
const (
	eventDelaySetting        = "fs_event_push_debounce"
	defaultEventDelay        = "1"
	upstreamEventDelay       = "5"
	eventDelayLoweredSetting = "fylvo_event_delay_lowered"
)

func lowerEventDelay(l logging.Logger, client *ent.Client, kv cache.Driver, ctx context.Context) error {
	return replaceOldDefault(l, client, kv, ctx, eventDelaySetting, upstreamEventDelay, defaultEventDelay, eventDelayLoweredSetting)
}

// replaceOldDefault gives an instance that still has the old default of a setting the new one, once
// (doneSetting remembers it): an admin who goes back to the old value afterwards keeps it. A
// default set by the environment stays too.
func replaceOldDefault(l logging.Logger, client *ent.Client, kv cache.Driver, ctx context.Context, name, oldValue, newValue, doneSetting string) error {
	n, err := client.Setting.Query().Where(setting.Name(doneSetting)).Count(schema.SkipSoftDelete(ctx))
	if err != nil {
		return fmt.Errorf("failed to query the setting %s: %w", doneSetting, err)
	}
	if n > 0 {
		return nil
	}

	if _, chosen := os.LookupEnv(EnvDefaultOverwritePrefix + name); !chosen {
		replaced, err := client.Setting.Update().
			Where(setting.Name(name), setting.Value(oldValue)).
			SetValue(newValue).
			Save(ctx)
		if err != nil {
			return fmt.Errorf("failed to replace the old default of %s: %w", name, err)
		}
		if replaced > 0 {
			l.Info("Changed the setting %s from the old default %s to %s.", name, oldValue, newValue)
			// The settings cache outlives a restart.
			if err := kv.Delete("setting_", name); err != nil {
				l.Warning("Failed to drop the cached setting %s: %s", name, err)
			}
		}
	}

	// Another node that starts at the same time can have been first.
	if err := client.Setting.Create().SetName(doneSetting).SetValue("1").Exec(ctx); err != nil && !ent.IsConstraintError(err) {
		return fmt.Errorf("failed to set %s: %w", doneSetting, err)
	}
	return nil
}
