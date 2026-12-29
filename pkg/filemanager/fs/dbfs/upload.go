package dbfs

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path"
	"sync"
	"time"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/activity"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/lock"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
)

func (f *DBFS) PreValidateUpload(ctx context.Context, dst *fs.URI, files ...fs.PreValidateFile) error {
	// Get navigator
	navigator, err := f.getNavigator(ctx, dst, NavigatorCapabilityUploadFile, NavigatorCapabilityLockFile)
	if err != nil {
		return err
	}

	dstFile, err := f.getFileByPath(ctx, navigator, dst)
	if err != nil {
		return fmt.Errorf("failed to get destination folder: %w", err)
	}

	if dstFile.Type() != types.FileTypeFolder {
		return fmt.Errorf("destination is not a folder")
	}

	// check ownership
	if !f.canAdd(ctx, dstFile) {
		return fs.ErrOwnerOnly
	}

	total := int64(0)
	for _, file := range files {
		total += file.Size
	}

	// Get parent folder storage policy and performs validation
	policy, err := f.getPreferredPolicy(ctx, dstFile)
	if err != nil {
		return err
	}

	// validate upload request
	for _, file := range files {
		if file.OmitName {
			if err := validateFileSize(file.Size, policy); err != nil {
				return err
			}
		} else {
			if err := validateNewFile(path.Base(file.Name), file.Size, policy); err != nil {
				return err
			}
		}
	}

	// Validate available capacity
	if err := f.validateUserCapacity(ctx, total, dstFile.Owner()); err != nil {
		return err
	}

	return nil
}

func (f *DBFS) PrepareUpload(ctx context.Context, req *fs.UploadRequest, opts ...fs.Option) (*fs.UploadSession, error) {
	// Fylvo: a negative size would lower the storage the user is counted for.
	if req.Props.Size < 0 {
		return nil, serializer.NewError(serializer.CodeParamErr, "File size cannot be negative", nil)
	}

	// Get navigator.
	requiredCaps := []NavigatorCapability{NavigatorCapabilityUploadFile, NavigatorCapabilityLockFile}
	if req.Props.EntityType != nil && *req.Props.EntityType == types.EntityTypeThumbnail {
		requiredCaps = []NavigatorCapability{NavigatorCapabilityGenerateThumb, NavigatorCapabilityLockFile}
	}
	navigator, err := f.getNavigator(ctx, req.Props.Uri, requiredCaps...)
	if err != nil {
		return nil, err
	}

	// Get most recent ancestor or target file
	ctx = context.WithValue(ctx, inventory.LoadFileEntity{}, true)
	ctx = context.WithValue(ctx, inventory.LoadFileMetadata{}, true) // Fylvo: for MetadataUploadNewFile
	ancestor, err := f.getFileByPath(ctx, navigator, req.Props.Uri)
	if err != nil && !ent.IsNotFound(err) {
		return nil, fmt.Errorf("failed to get ancestor: %w", err)
	}

	if ancestor.IsSymbolic() {
		return nil, ErrSymbolicFolderFound
	}

	fileExisted := false
	if ancestor.Uri(false).IsSame(req.Props.Uri, hashid.EncodeUserID(f.hasher, f.user.ID)) {
		fileExisted = true
	}

	// Fylvo: a conditional update that must replace a file fails if there is none.
	if err := checkPreviousRequired(req.Props, fileExisted); err != nil {
		return nil, err
	}

	// Fylvo: who may only add files never replaces one. If the name is taken, the upload
	// goes next to it under a free name. (The answer names the address used, so a visitor
	// can tell from it that the name was taken. That is accepted.)
	taken := fileExisted
	if !taken && !f.canWrite(ctx, ancestor) && f.canAdd(ctx, ancestor) {
		// Fylvo: another spelling of the name is taken for them as well.
		if taken, err = f.nameTaken(ctx, ancestor, req.Props.Uri); err != nil {
			return nil, err
		}
	}
	if taken && !f.canWrite(ctx, ancestor) && f.canAdd(ctx, ancestor) {
		// Fylvo: a conditional update asked to replace this very file, not for a copy of it.
		if req.Props.PreviousRequired {
			return nil, fs.ErrOwnerOnly
		}

		free, err := f.freeName(ctx, navigator, req.Props.Uri)
		if err != nil {
			return nil, err
		}

		req.Props.Uri = free
		req.Props.EntityType = nil
		req.Props.PreviousVersion = ""
		req.Props.ExpectedFileID = 0
		return f.PrepareUpload(ctx, req, opts...)
	}

	// If file already exist, and update operation is suspended or existing file is not a file
	if fileExisted && (req.Props.EntityType == nil || ancestor.Type() != types.FileTypeFile) {
		return nil, fs.ErrFileExisted
	}

	// If file not exist, only empty entity / version entity is allowed
	if !fileExisted && (req.Props.EntityType != nil && *req.Props.EntityType != types.EntityTypeVersion) {
		return nil, fs.ErrPathNotExist
	}

	// A new file needs the right to add. A new version of a file needs the right to change
	// it; who has only the right to add was sent to a free name above.
	if !f.canAdd(ctx, ancestor) {
		return nil, fs.ErrOwnerOnly
	}

	// Fylvo: metadata sent along with an upload is the owner's to set, like any other metadata.
	if len(req.Props.Metadata) > 0 && !f.isOwnerCall(ctx, ancestor) {
		return nil, fs.ErrOwnerOnly
	}

	// Lock target
	lockedPath := ancestor.RootUri().JoinRaw(req.Props.Uri.PathTrimmed())
	lr := &LockByPath{lockedPath, ancestor, types.FileTypeFile, ""}
	ls, err := f.acquireByPath(ctx, time.Until(req.Props.ExpireAt), f.user, false, fs.LockApp(fs.ApplicationUpload), lr)
	defer func() { _ = f.Release(ctx, ls) }()
	ctx = fs.LockSessionToContext(ctx, ls)
	// Fylvo: a conditional update is checked against the file as it is under the lock.
	if fileExisted && (req.Props.PreviousVersion != "" || req.Props.ExpectedFileID != 0) {
		current, recheckErr := f.recheckUploadTarget(ctx, navigator, req.Props, ancestor, err)
		if recheckErr != nil {
			return nil, recheckErr
		}
		ancestor, err = current, nil
	}
	if err != nil {
		return nil, err
	}

	// Get parent folder storage policy and performs validation
	var (
		policy *ent.StoragePolicy
	)
	if req.ImportFrom == nil {
		policy, err = f.getPreferredPolicy(ctx, ancestor)
	} else {
		policy, err = f.storagePolicyClient.GetPolicyByID(ctx, req.Props.PreferredStoragePolicy)
	}
	if err != nil {
		return nil, err
	}

	// Encryption setting
	var (
		encryptMetadata *types.EncryptMetadata
	)
	if !policy.Settings.Encryption || req.ImportFrom != nil || len(req.Props.EncryptionSupported) == 0 {
		req.Props.EncryptionSupported = nil
	} else {
		res, err := f.generateEncryptMetadata(ctx, req, policy)
		if err != nil {
			return nil, serializer.NewError(serializer.CodeInternalSetting, "Failed to generate encrypt metadata", err)
		}
		encryptMetadata = res
	}

	// validate upload request
	if err := validateNewFile(req.Props.Uri.Name(), req.Props.Size, policy); err != nil {
		return nil, err
	}

	owner := ancestor.Owner()
	capacity, err := f.Capacity(ctx, owner)
	if err != nil {
		return nil, fmt.Errorf("failed to get user capacity: %s", err)
	}
	if err := f.validateUserCapacityRaw(ctx, req.Props.Size, capacity); err != nil {
		return nil, err
	}

	// Fylvo: an upload that comes in over a share link counts against the limit of that link.
	if err := f.reserveLinkUpload(ctx, navigator, ancestor, req.Props.Size); err != nil {
		return nil, err
	}

	// Generate save path by storage policy
	isThumbnailAndPolicyNotAvailable := policy.ID != ancestor.Model.StoragePolicyFiles &&
		(req.Props.EntityType != nil && *req.Props.EntityType == types.EntityTypeThumbnail) &&
		req.ImportFrom == nil
	if req.Props.SavePath == "" || isThumbnailAndPolicyNotAvailable {
		req.Props.SavePath = generateSavePath(policy, req, f.user)
		if isThumbnailAndPolicyNotAvailable {
			// Fylvo: own name per thumbnail upload, as in manager.generateThumb.
			savePath, ok := util.UniqueThumbPath(path.Clean(util.ReplaceMagicVar(f.settingClient.ThumbEntitySuffix(ctx), fs.Separator, true, true, time.Now(), f.user.ID, req.Props.Uri.Name(), req.Props.Uri.Path(), req.Props.SavePath)))
			if !ok {
				return nil, serializer.NewError(serializer.CodeParamErr, "Thumbnail file name too long", nil)
			}
			req.Props.SavePath = savePath
		}
	}

	// Create upload placeholder
	var (
		fileId     int
		entityId   int
		lockToken  string
		targetFile *ent.File
	)
	fc, dbTx, ctx, err := inventory.WithTx(ctx, f.fileClient)
	if err != nil {
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to start transaction", err)
	}

	if err := dbTx.ReserveStorage(ctx, f.userClient, owner.ID, req.Props.Size, capacity.Total); err != nil {
		_ = inventory.Rollback(dbTx)
		if errors.Is(err, inventory.ErrInsufficientCapacity) {
			return nil, fs.ErrInsufficientCapacity
		}
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to reserve storage capacity", err)
	}

	if fileExisted {
		entityType := types.EntityTypeVersion
		if req.Props.EntityType != nil {
			entityType = *req.Props.EntityType
		}
		entity, err := f.CreateEntity(ctx, ancestor, policy, entityType, req,
			WithPreviousVersion(req.Props.PreviousVersion),
			fs.WithUploadRequest(req),
			WithEncryptMetadata(encryptMetadata),
			WithRemoveStaleEntities(),
		)
		if err != nil {
			_ = inventory.Rollback(dbTx)
			return nil, fmt.Errorf("failed to create new entity: %w", err)
		}
		fileId = ancestor.ID()
		entityId = entity.ID()
		targetFile = ancestor.Model
	} else {
		uploadPlaceholder, err := f.Create(ctx, req.Props.Uri, types.FileTypeFile,
			fs.WithUploadRequest(req),
			WithPreferredStoragePolicy(policy),
			WithErrorOnConflict(),
			WithAncestor(ancestor),
			WithEncryptMetadata(encryptMetadata),
		)
		if err != nil {
			_ = inventory.Rollback(dbTx)
			return nil, fmt.Errorf("failed to create upload placeholder: %w", err)
		}

		fileId = uploadPlaceholder.ID()
		entityId = uploadPlaceholder.Entities()[0].ID()
		targetFile = uploadPlaceholder.(*File).Model
	}

	if req.ImportFrom == nil {
		// create metadata to record uploading entity id
		uploadMetadata := map[string]string{
			MetadataUploadSessionID: req.Props.UploadSessionID,
		}
		// Fylvo: note when the upload made the file, so the clean-up of an abandoned upload knows that
		// the file goes with it. A new upload to a file that was never finished takes the note over.
		if !fileExisted || (ancestor.PrimaryEntityID() == 0 && ancestor.Metadata()[MetadataUploadNewFile] != "") {
			uploadMetadata[MetadataUploadNewFile] = req.Props.UploadSessionID
		}
		if err := fc.UpsertMetadata(ctx, targetFile, uploadMetadata, nil); err != nil {
			_ = inventory.Rollback(dbTx)
			return nil, serializer.NewError(serializer.CodeDBError, "Failed to update upload session metadata", err)
		}
	}

	if err := inventory.CommitWithStorageDiff(ctx, dbTx, f.l, f.userClient); err != nil {
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to commit file upload preparation", err)
	}

	if req.ImportFrom == nil {
		// If not importing, we can keep the lock
		// Fylvo: only from here on, an upload that failed above must not leave its lock behind.
		lockToken = ls.Exclude(lr, f.user, f.hasher)
	}

	session := &fs.UploadSession{
		Props: &fs.UploadProps{
			Uri:                 req.Props.Uri,
			Size:                req.Props.Size,
			SavePath:            req.Props.SavePath,
			LastModified:        req.Props.LastModified,
			UploadSessionID:     req.Props.UploadSessionID,
			ExpireAt:            req.Props.ExpireAt,
			EntityType:          req.Props.EntityType,
			Metadata:            req.Props.Metadata,
			ClientSideEncrypted: req.Props.ClientSideEncrypted,
		},
		FileID:         fileId,
		NewFileCreated: !fileExisted,
		Importing:      req.ImportFrom != nil,
		EntityID:       entityId,
		UID:            f.user.ID,
		Policy:         policy,
		CallbackSecret: util.RandStringRunesCrypto(32),
		LockToken:      lockToken, // Prevent lock being released.
	}

	if encryptMetadata != nil {
		session.EncryptMetadata = encryptMetadata
	}

	// TODO: frontend should create new upload session if resumed session does not exist.
	return session, nil
}

func (f *DBFS) CompleteUpload(ctx context.Context, session *fs.UploadSession) (fs.File, error) {
	// Get placeholder file
	// Fylvo: with its metadata, to tell a new file from a new version (MetadataUploadNewFile).
	file, err := f.Get(context.WithValue(ctx, inventory.LoadFileMetadata{}, true), session.Props.Uri, WithFileEntities(), WithNotRoot())
	if err != nil {
		return nil, fmt.Errorf("failed to get placeholder file: %w", err)
	}

	filePrivate := file.(*File)
	_, newByThisUpload := filePrivate.Metadata()[MetadataUploadNewFile]

	// Fylvo: the right to write is checked again when the upload is finished. A member
	// who lost the edit right in the meantime cannot complete an upload started before.
	if !f.canAdd(ctx, filePrivate) {
		return nil, fs.ErrOwnerOnly
	}

	// Confirm locks on placeholder file
	// Fylvo: the confirmed lock is held until the new version is committed, so nobody can
	// release it or take it over while this upload becomes the current version.
	releaseHold := func() {}
	if session.LockToken != "" {
		release, ls, err := f.ConfirmLock(ctx, file, file.Uri(false), session.LockToken)
		if err != nil {
			return nil, fs.ErrLockExpired.WithError(err)
		}

		releaseHold = sync.OnceFunc(release)
		defer releaseHold()
		ctx = fs.LockSessionToContext(ctx, ls)
	}

	// Update placeholder entity to actual desired entity
	entityType := types.EntityTypeVersion
	if session.Props.EntityType != nil {
		entityType = *session.Props.EntityType
	}

	// Check version retention policy
	owner := filePrivate.Owner()
	// Max allowed versions
	maxVersions := 1
	if entityType == types.EntityTypeVersion &&
		owner.Settings.VersionRetention &&
		(len(owner.Settings.VersionRetentionExt) == 0 || util.IsInExtensionList(owner.Settings.VersionRetentionExt, file.Name())) {
		// Retention is enabled for this file
		maxVersions = owner.Settings.VersionRetentionMax
		if maxVersions == 0 {
			// Unlimited versions
			maxVersions = math.MaxInt32
		}
	}

	// Start transaction to update file
	fc, tx, ctx, err := inventory.WithTx(ctx, f.fileClient)
	if err != nil {
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to start transaction", err)
	}

	err = fc.UpgradePlaceholder(ctx, filePrivate.Model, session.Props.LastModified, session.EntityID, entityType)
	if err != nil {
		_ = inventory.Rollback(tx)
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to update placeholder file", err)
	}

	// Remove metadata that are defined in upload session
	err = fc.RemoveMetadata(ctx, filePrivate.Model, MetadataUploadSessionID, MetadataUploadNewFile, ThumbDisabledKey)
	if err != nil {
		_ = inventory.Rollback(tx)
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to update placeholder metadata", err)
	}

	if len(session.Props.Metadata) > 0 {
		if err := fc.UpsertMetadata(ctx, filePrivate.Model, session.Props.Metadata, nil); err != nil {
			_ = inventory.Rollback(tx)
			return nil, serializer.NewError(serializer.CodeDBError, "Failed to upsert placeholder metadata", err)
		}
	}

	diff, err := fc.CapEntities(ctx, filePrivate.Model, owner, maxVersions, entityType)
	if err != nil {
		_ = inventory.Rollback(tx)
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to cap version entities", err)
	}
	tx.AppendStorageDiff(diff)

	if entityType == types.EntityTypeVersion {
		// If updating version entity, we need to cap all existing thumbnail entity to let it re-generate.
		diff, err = fc.CapEntities(ctx, filePrivate.Model, owner, 0, types.EntityTypeThumbnail)
		if err != nil {
			_ = inventory.Rollback(tx)
			return nil, serializer.NewError(serializer.CodeDBError, "Failed to cap thumbnail entities", err)
		}

		tx.AppendStorageDiff(diff)
	}

	if err := inventory.CommitWithStorageDiff(ctx, tx, f.l, f.userClient); err != nil {
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to commit file change", err)
	}

	// Unlock file
	releaseHold()
	if session.LockToken != "" {
		// Fylvo: a lock that ran out during the commit is gone already; the upload is done.
		if err := f.ls.Unlock(time.Now(), session.LockToken); err != nil && !errors.Is(err, lock.ErrNoSuchLock) {
			return nil, serializer.NewError(serializer.CodeLockConflict, "Failed to unlock file", err)
		}
	}

	// A thumbnail does not change the file.
	if newByThisUpload {
		f.emitFileCreated(ctx, filePrivate)
	} else if entityType != types.EntityTypeThumbnail {
		f.emitFileModified(ctx, filePrivate)
	}
	if entityType == types.EntityTypeVersion {
		uploaded := activity.FileUpdate
		if newByThisUpload {
			uploaded = activity.FileUpload
		}
		activity.Record(ctx, f.activityEntry(uploaded, filePrivate, session.Props.Uri))
	}

	file, err = f.Get(ctx, session.Props.Uri, WithFileEntities(), WithNotRoot())
	if err != nil {
		return nil, fmt.Errorf("failed to get updated file: %w", err)
	}

	return file, nil
}

// This function will be used:
// - File still locked by uplaod session
// - File unlocked, upload session valid
// - File unlocked, upload session not valid
func (f *DBFS) CancelUploadSession(ctx context.Context, path *fs.URI, sessionID string, session *fs.UploadSession) ([]fs.Entity, *fs.IndexDiff, error) {
	// Fylvo: removing an unfinished upload is no change of the user's files.
	ctx = activity.Skip(ctx)
	// Get placeholder file
	file, err := f.Get(ctx, path, WithFileEntities(), WithNotRoot())
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get placeholder file: %w", err)
	}

	filePrivate := file.(*File)

	// Make sure presented upload session is valid
	if session != nil && (session.UID != f.user.ID || session.FileID != file.ID()) {
		return nil, nil, serializer.NewError(serializer.CodeNotFound, "Upload session not found", nil)
	}

	// Confirm locks on placeholder file
	if session != nil && session.LockToken != "" {
		release, ls, err := f.ConfirmLock(ctx, file, file.Uri(false), session.LockToken)
		if err == nil {
			release()
			ctx = fs.LockSessionToContext(ctx, ls)
			// Fylvo: the lock of the upload guards the placeholder until it is removed below.
			// Make sure it does not run out on the way. If it is gone, the upload has ended.
			if _, err := f.ls.Refresh(time.Now(), time.Minute, session.LockToken); err != nil {
				return nil, nil, serializer.NewError(serializer.CodeNotFound, "Upload session not found", err)
			}
		}
	}

	// Fylvo: the uploader may cancel an upload of their own, the session was matched
	// against the user above. Without a session the right to write decides.
	if session == nil && !f.canWrite(ctx, filePrivate) {
		return nil, nil, fs.ErrOwnerOnly
	}

	// Lock file
	ls, err := f.acquireByPath(ctx, -1, f.user, true, fs.LockApp(fs.ApplicationUpload),
		&LockByPath{filePrivate.Uri(true), filePrivate, filePrivate.Type(), ""})
	defer func() { _ = f.Release(ctx, ls) }()
	ctx = fs.LockSessionToContext(ctx, ls)
	if err != nil {
		return nil, nil, err
	}

	// Fylvo: from here on the lock keeps the path as it is. Before, another file may have
	// taken the place of the one checked above, if the lock of the upload had run out, or
	// the upload may have been completed. What follows works on the file as it is now.
	current, err := f.Get(ctx, path, WithFileEntities(), WithNotRoot())
	if err != nil || current.ID() != filePrivate.ID() {
		return nil, nil, serializer.NewError(serializer.CodeNotFound, "Upload session not found", err)
	}
	filePrivate = current.(*File)

	// Find placeholder entity
	var entity fs.Entity
	for _, e := range filePrivate.Entities() {
		if sid := e.UploadSessionID(); sid != nil && sid.String() == sessionID {
			entity = e
			break
		}
	}

	if entity == nil {
		// Given upload session does not exist
		// Fylvo: its marks go, if it left any; those of another upload stay.
		if err := f.removeUploadMarks(ctx, filePrivate, sessionID); err != nil {
			return nil, nil, err
		}
		return nil, nil, nil
	}

	if session != nil && session.LockToken != "" {
		defer func() {
			if err := f.ls.Unlock(time.Now(), session.LockToken); err != nil {
				f.l.Warning("Failed to unlock file %q: %s", filePrivate.Uri(true).String(), err)
			}
		}()
	}

	// Fylvo: the file goes with the upload only if the upload created it. A file that was
	// there before can be empty and then holds nothing but the placeholder as well; it stays.
	// Without a session only the owner removes the file, as before.
	createdByUpload := session != nil && session.NewFileCreated
	if len(filePrivate.Entities()) == 1 && filePrivate.PrimaryEntityID() == 0 &&
		(createdByUpload || (session == nil && f.isOwnerCall(ctx, filePrivate))) {
		// Only one placeholder entity, just delete this file
		entities, indexDiff, err := f.Delete(WithBypassOwnerCheck(ctx), []*fs.URI{path})
		return entities, indexDiff, err
	}

	// Delete place holder entity (it removes the upload marks as well)
	// Fylvo: the thumbnail setting stays. No new version came, so nothing changed for it, and
	// a failed upload by a member must not undo a setting of the owner.
	defer inventory.BeginStorageChange()()
	storageDiff, err := f.deleteEntity(ctx, filePrivate, entity.ID())
	if err != nil {
		return nil, nil, fmt.Errorf("failed to delete placeholder entity: %w", err)
	}

	if err := f.userClient.ApplyStorageDiff(ctx, storageDiff); err != nil {
		return nil, nil, fmt.Errorf("failed to apply storage diff: %w", err)
	}

	return nil, nil, nil
}
