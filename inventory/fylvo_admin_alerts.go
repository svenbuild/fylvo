package inventory

import (
	"context"
	"fmt"
	"os"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/schema"
	"github.com/cloudreve/Cloudreve/v4/ent/setting"
)

// AdminAlertsSetting switches the messages to the admins on (Fylvo, see pkg/alerts).
const AdminAlertsSetting = "admin_alerts_enabled"

// ensureAdminAlertsSetting adds the setting to an instance from before it: only what has a row
// can be changed in the admin area.
func ensureAdminAlertsSetting(client *ent.Client, ctx context.Context) error {
	value := "1"
	if override, ok := os.LookupEnv(EnvDefaultOverwritePrefix + AdminAlertsSetting); ok {
		value = override
	}
	return ensureSetting(client, ctx, AdminAlertsSetting, value)
}

// ensureSetting adds a setting that is missing. A soft-deleted row still takes the name (unique
// index), so it counts as present.
func ensureSetting(client *ent.Client, ctx context.Context, name, value string) error {
	exists, err := client.Setting.Query().Where(setting.Name(name)).Exist(schema.SkipSoftDelete(ctx))
	if err != nil {
		return fmt.Errorf("failed to query setting %q: %w", name, err)
	}
	if exists {
		return nil
	}
	// Another instance with the same database may have added it just now.
	if err := client.Setting.Create().SetName(name).SetValue(value).Exec(ctx); err != nil && !ent.IsConstraintError(err) {
		return fmt.Errorf("failed to add setting %q: %w", name, err)
	}
	return nil
}
