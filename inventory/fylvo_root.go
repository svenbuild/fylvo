package inventory

import (
	"context"
	"fmt"

	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/ent/user"
)

// CreateRootOnce makes the root folder of a user who has none. The first requests of a new account come at the
// same moment, and the database allows several roots: their unique index has the parent folder, which is NULL.
func CreateRootOnce(ctx context.Context, files FileClient, owner int) error {
	files, tx, ctx, err := WithTx(ctx, files)
	if err != nil {
		return err
	}
	// Changes nothing, but the next request waits here until this one is stored.
	if err := files.GetClient().User.Update().Where(user.ID(owner)).AddStorage(0).Exec(ctx); err != nil {
		_ = Rollback(tx)
		return fmt.Errorf("failed to lock the user: %w", err)
	}
	made, err := files.GetClient().File.Query().Where(file.OwnerID(owner), file.FileChildrenIsNil(), file.Name(RootFolderName)).Exist(ctx)
	if err == nil && !made {
		_, err = files.CreateFolder(ctx, nil, &CreateFolderParameters{Owner: owner, Name: RootFolderName})
	}
	if err != nil {
		_ = Rollback(tx)
		return err
	}
	return Commit(tx)
}
