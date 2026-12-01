package inventory

import (
	"context"
	"fmt"
	"os"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/schema"
	"github.com/cloudreve/Cloudreve/v4/ent/setting"
)

// ChecksumsSetting switches the checksums of files on (Fylvo, see pkg/checksums).
const ChecksumsSetting = "fylvo_checksums_enabled"

// ensureChecksumsSetting adds the setting, switched off, to an instance from before it.
func ensureChecksumsSetting(client *ent.Client, ctx context.Context) error {
	exists, err := client.Setting.Query().Where(setting.Name(ChecksumsSetting)).Exist(schema.SkipSoftDelete(ctx))
	if err != nil {
		return fmt.Errorf("failed to query the setting of the checksums: %w", err)
	}
	if exists {
		return nil
	}
	value := "0"
	if override, ok := os.LookupEnv(EnvDefaultOverwritePrefix + ChecksumsSetting); ok {
		value = override
	}
	// Another instance with the same database may have added it just now.
	if err := client.Setting.Create().SetName(ChecksumsSetting).SetValue(value).Exec(ctx); err != nil && !ent.IsConstraintError(err) {
		return fmt.Errorf("failed to add the setting of the checksums: %w", err)
	}
	return nil
}
