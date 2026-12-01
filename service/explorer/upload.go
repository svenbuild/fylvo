package explorer

import (
	"context"
	"fmt"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/connected"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/manager"
	"github.com/cloudreve/Cloudreve/v4/pkg/hashid"
	"github.com/cloudreve/Cloudreve/v4/pkg/request"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/gin-gonic/gin"
)

// CreateUploadSessionService service to get the upload credential
type (
	CreateUploadSessionParameterCtx struct{}
	CreateUploadSessionService      struct {
		Uri                 string            `json:"uri" binding:"required"`
		Size                int64             `json:"size" binding:"min=0"`
		LastModified        int64             `json:"last_modified"`
		MimeType            string            `json:"mime_type"`
		PolicyID            string            `json:"policy_id"`
		Metadata            map[string]string `json:"metadata" binding:"max=256"`
		EntityType          string            `json:"entity_type" binding:"eq=|eq=live_photo|eq=version"`
		EncryptionSupported []types.Cipher    `json:"encryption_supported"`
		Previous            string            `json:"previous" form:"previous"`
		// Fylvo: fail with 40904 instead of creating the file when there is none to replace.
		PreviousRequired bool `json:"previous_required" form:"previous_required"`
		// Fylvo: the id of the file to replace, see fs.UploadProps.
		FileID string `json:"file_id"`
		// Fylvo: the id the session gets, chosen by the client: a new random v4 UUID (lower case, with
		// dashes) for every request, so that the client can cancel the upload (DELETE /file/upload) even
		// if the answer gets lost. Refused with 409 if the id is in use or was used, whoever by. Anything
		// else than such a UUID is ignored and the server makes the id, as without this field. Older
		// servers and connected storages always do, so the id in the answer is the one to go on with.
		SessionID string `json:"session_id"`
	}
)

// Create creates a new upload session
func (service *CreateUploadSessionService) Create(c context.Context) (*UploadSessionResponse, error) {
	// Fylvo: an upload into a connected storage goes straight on to its provider.
	if uri, ok := connectedURI(service.Uri); ok {
		return connectedCreateUpload(c, uri, service)
	}
	dep := dependency.FromContext(c)
	user := inventory.UserFromContext(c)
	m := manager.NewFileManager(dep, user)
	defer m.Recycle()

	uri, err := fs.NewUriFromString(service.Uri)
	if err != nil {
		return nil, serializer.NewError(serializer.CodeParamErr, "unknown uri", err)
	}

	var entityType *types.EntityType
	switch service.EntityType {
	case "live_photo":
		livePhoto := types.EntityTypeLivePhoto
		entityType = &livePhoto
	case "version":
		version := types.EntityTypeVersion
		entityType = &version
	}

	hasher := dep.HashIDEncoder()
	policyId := 0
	if service.PolicyID != "" {
		policyId, err = hasher.Decode(service.PolicyID, hashid.PolicyID)
		if err != nil {
			return nil, serializer.NewError(serializer.CodeParamErr, "unknown policy id", err)
		}
	}

	uploadRequest := &fs.UploadRequest{
		Props: &fs.UploadProps{
			Uri:  uri,
			Size: service.Size,

			UploadSessionID:        service.SessionID,
			PreviousVersion:        service.Previous,
			PreviousRequired:       service.PreviousRequired,
			ExpectedFileID:         expectedFileID(service.FileID, hasher),
			MimeType:               service.MimeType,
			Metadata:               service.Metadata,
			EntityType:             entityType,
			PreferredStoragePolicy: policyId,
			EncryptionSupported:    service.EncryptionSupported,
			ClientSideEncrypted:    len(service.EncryptionSupported) > 0,
		},
	}

	if service.LastModified > 0 {
		lastModified := time.UnixMilli(service.LastModified)
		uploadRequest.Props.LastModified = &lastModified
	}

	credential, err := m.CreateUploadSession(c, uploadRequest)
	if err != nil {
		return nil, err
	}

	return BuildUploadSessionResponse(credential, hasher), nil
}

type (
	UploadParameterCtx struct{}
	// UploadService upload service for local policies
	UploadService struct {
		ID    string `uri:"sessionId" binding:"required"`
		Index int    `uri:"index" form:"index" binding:"min=0"`
	}
)

// LocalUpload handles local file part uploads
func (service *UploadService) LocalUpload(c *gin.Context) error {
	dep := dependency.FromContext(c)
	kv := dep.KV()

	// Fylvo: the clean-up of abandoned uploads leaves a session alone while a request writes to it.
	// Marked before the session is looked up, so no request it lets through is missed.
	gate, done := manager.TrackUploadRequest(service.ID)
	defer done()

	uploadSessionRaw, ok := kv.Get(manager.UploadSessionCachePrefix + service.ID)
	if !ok {
		return serializer.NewError(serializer.CodeUploadSessionExpired, "", nil)
	}

	uploadSession := uploadSessionRaw.(fs.UploadSession)

	user := inventory.UserFromContext(c)
	m := manager.NewFileManager(dep, user)
	defer m.Recycle()

	if uploadSession.UID != user.ID {
		return serializer.NewError(serializer.CodeUploadSessionExpired, "", nil)
	}

	// Fylvo: nothing is stored any more after a completion that failed.
	if gate.Ended(&uploadSession) {
		return manager.ErrUploadEnded
	}

	// Confirm upload session and chunk index
	placeholder, err := m.ConfirmUploadSession(c, &uploadSession, service.Index)
	if err != nil {
		return err
	}

	return processChunkUpload(c, m, &uploadSession, service.Index, placeholder, fs.ModeOverwrite, gate)
}

func processChunkUpload(c *gin.Context, m manager.FileManager, session *fs.UploadSession, index int, file fs.File, mode fs.WriteMode, gate *manager.UploadGate) error {
	// get the file size and check that it meets the part requirements
	chunkSize := session.ChunkSize
	isLastChunk := session.ChunkSize == 0 || int64(index+1)*chunkSize >= session.Props.Size
	expectedLength := chunkSize
	if isLastChunk {
		expectedLength = session.Props.Size - int64(index)*chunkSize
	}

	rc, fileSize, err := request.SniffContentLength(c.Request)
	if err != nil || (expectedLength != fileSize) {
		return serializer.NewError(
			serializer.CodeInvalidContentLength,
			fmt.Sprintf("Invalid Content-Length (expected: %d)", expectedLength),
			err,
		)
	}

	// overwriting must be allowed for parts after the first
	if index > 0 {
		mode |= fs.ModeOverwrite
	}

	req := &fs.UploadRequest{
		File:   rc,
		Offset: chunkSize * int64(index),
		Props:  session.Props.Copy(),
		Mode:   mode,

		WrapWriter: gate.Writer,
	}

	// run the upload
	err = m.Upload(c, req, session.Policy, session)
	if err != nil {
		return err
	}

	if rc, ok := req.File.(request.LimitReaderCloser); ok {
		if rc.Count() != expectedLength {
			err := fmt.Errorf("uploaded data(%d) does not match purposed size(%d)", rc.Count(), req.Props.Size)
			return serializer.NewError(serializer.CodeIOFailed, "Uploaded data does not match purposed size", err)
		}
	}

	// Finish upload only after every chunk has been received. When the client
	// uploads chunks concurrently the last-indexed chunk can arrive before some
	// earlier chunks; relying solely on isLastChunk would trigger CompleteUpload
	// prematurely and truncate later-arriving chunks.
	allReceived, err := m.MarkChunkUploaded(c, session, index)
	if err != nil {
		return err
	}
	if gate.Ended(session) {
		return manager.ErrUploadEnded
	}
	if allReceived {
		_, err := m.CompleteUpload(c, session)
		if err != nil {
			gate.Fail()
			return fmt.Errorf("failed to complete upload: %w", err)
		}
	}

	return nil
}

type (
	DeleteUploadSessionParameterCtx struct{}
	DeleteUploadSessionService      struct {
		ID  string `json:"id" binding:"required"`
		Uri string `json:"uri" binding:"required"`
	}
)

// Delete deletes the specified upload session
func (service *DeleteUploadSessionService) Delete(c *gin.Context) error {
	// Fylvo: an upload into a connected storage is cancelled at its provider.
	if uri, ok := connectedURI(service.Uri); ok || connected.IsUploadID(service.ID) {
		return connectedCancelUpload(c, uri, service)
	}
	dep := dependency.FromContext(c)
	user := inventory.UserFromContext(c)
	m := manager.NewFileManager(dep, user)
	defer m.Recycle()

	uri, err := fs.NewUriFromString(service.Uri)
	if err != nil {
		return serializer.NewError(serializer.CodeParamErr, "unknown uri", err)
	}

	return m.CancelUploadSession(c, uri, service.ID)
}
