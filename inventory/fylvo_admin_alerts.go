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
	exists, err := client.Setting.Query().Where(setting.Name(AdminAlertsSetting)).Exist(schema.SkipSoftDelete(ctx))
	if err != nil {
		return fmt.Errorf("failed to query the setting of the messages to admins: %w", err)
	}
	if exists {
		return nil
	}
	value := "1"
	if override, ok := os.LookupEnv(EnvDefaultOverwritePrefix + AdminAlertsSetting); ok {
		value = override
	}
	return client.Setting.Create().SetName(AdminAlertsSetting).SetValue(value).Exec(ctx)
}
