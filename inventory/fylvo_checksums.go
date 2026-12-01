package inventory

import (
	"context"
	"fmt"
	"os"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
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

// FolderNames returns the names of the folders that files are in, from the top.
func FolderNames(ctx context.Context, client *ent.Client, files []int) (map[int][]string, error) {
	known := map[int]*ent.File{}
	for ids := files; len(ids) > 0; {
		found, err := client.File.Query().Where(file.IDIn(ids...)).Select(file.FieldName, file.FieldFileChildren).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to list folders: %w", err)
		}
		ids = nil
		for _, f := range found {
			known[f.ID] = f
		}
		for _, f := range found {
			if f.FileChildren != 0 && known[f.FileChildren] == nil {
				ids = append(ids, f.FileChildren)
			}
		}
	}

	res := map[int][]string{}
	for _, id := range files {
		f := known[id]
		for range len(known) {
			if f == nil {
				break
			}
			// The topmost one is the account itself.
			if f = known[f.FileChildren]; f != nil && f.FileChildren != 0 {
				res[id] = append([]string{f.Name}, res[id]...)
			}
		}
	}
	return res, nil
}
