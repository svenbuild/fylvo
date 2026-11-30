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

// Fylvo: the web app and the Android app stay signed in for 90 days without being used, as the
// desktop app does, instead of the 2 weeks of Cloudreve.
const (
	refreshTTLSetting       = "refresh_token_ttl"
	defaultRefreshTTL       = "7776000"
	upstreamRefreshTTL      = "1209600"
	refreshTTLRaisedSetting = "fylvo_refresh_ttl_raised"
)

// raiseSessionTTL gives an instance that still has the old default the new one, once: an admin
// who goes back to 2 weeks afterwards keeps them. A default set by the environment stays too.
func raiseSessionTTL(l logging.Logger, client *ent.Client, kv cache.Driver, ctx context.Context) error {
	n, err := client.Setting.Query().Where(setting.Name(refreshTTLRaisedSetting)).Count(schema.SkipSoftDelete(ctx))
	if err != nil {
		return fmt.Errorf("failed to query the sign-in time setting: %w", err)
	}
	if n > 0 {
		return nil
	}

	if _, chosen := os.LookupEnv(EnvDefaultOverwritePrefix + refreshTTLSetting); !chosen {
		raised, err := client.Setting.Update().
			Where(setting.Name(refreshTTLSetting), setting.Value(upstreamRefreshTTL)).
			SetValue(defaultRefreshTTL).
			Save(ctx)
		if err != nil {
			return fmt.Errorf("failed to raise the sign-in time: %w", err)
		}
		if raised > 0 {
			l.Info("Raised the time an unused sign-in lasts from 14 to 90 days.")
			// The settings cache outlives a restart.
			if err := kv.Delete("setting_", refreshTTLSetting); err != nil {
				l.Warning("Failed to drop the cached sign-in time: %s", err)
			}
		}
	}

	return client.Setting.Create().SetName(refreshTTLRaisedSetting).SetValue("1").Exec(ctx)
}
