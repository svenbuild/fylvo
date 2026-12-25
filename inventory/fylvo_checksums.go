package inventory

import (
	"context"
	"fmt"
	"os"

	"github.com/cloudreve/Cloudreve/v4/ent"
)

// ChecksumsSetting switches the checksums of files on (Fylvo, see pkg/checksums).
const ChecksumsSetting = "fylvo_checksums_enabled"

// ensureChecksumsSetting adds the setting, switched off, to an instance from before it.
func ensureChecksumsSetting(client *ent.Client, ctx context.Context) error {
	value := "0"
	if override, ok := os.LookupEnv(EnvDefaultOverwritePrefix + ChecksumsSetting); ok {
		value = override
	}
	return ensureSetting(client, ctx, ChecksumsSetting, value)
}

// FolderNames returns the names of the folders that files are in, from the top.
func FolderNames(ctx context.Context, client *ent.Client, files []int) (map[int][]string, error) {
	known, err := WithFoldersAbove(ctx, client, files)
	if err != nil {
		return nil, fmt.Errorf("failed to list folders: %w", err)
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
