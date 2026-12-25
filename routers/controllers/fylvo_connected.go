package controllers

import (
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/cloudreve/Cloudreve/v4/service/explorer"
	"github.com/cloudreve/Cloudreve/v4/service/fylvo"
	"github.com/gin-gonic/gin"
)

// Fylvo connected storages.

// FylvoConnectedList returns the connected storages of the current account.
func FylvoConnectedList(c *gin.Context) {
	res, err := fylvo.ConnectedList(c)
	fylvoRespond(c, res, err)
}

// FylvoConnectedAuthorize starts connecting a storage.
func FylvoConnectedAuthorize(c *gin.Context) {
	service := ParametersFromContext[*fylvo.ConnectedAuthorizeService](c, fylvo.ConnectedAuthorizeParamCtx{})
	res, err := service.Authorize(c)
	fylvoRespond(c, res, err)
}

// FylvoConnectedFinish completes connecting a storage.
func FylvoConnectedFinish(c *gin.Context) {
	service := ParametersFromContext[*fylvo.ConnectedFinishService](c, fylvo.ConnectedFinishParamCtx{})
	res, err := service.Finish(c)
	fylvoRespond(c, res, err)
}

// FylvoConnectedRename renames a connected storage.
func FylvoConnectedRename(c *gin.Context) {
	service := ParametersFromContext[*fylvo.ConnectedRenameService](c, fylvo.ConnectedRenameParamCtx{})
	res, err := service.Rename(c, c.Param("id"))
	fylvoRespond(c, res, err)
}

// FylvoConnectedDisconnect disconnects a storage.
func FylvoConnectedDisconnect(c *gin.Context) {
	fylvoRespond(c, nil, fylvo.ConnectedDisconnect(c, c.Param("id")))
}

// FylvoConnectedCapacity returns the fill level of a connected storage.
func FylvoConnectedCapacity(c *gin.Context) {
	res, err := explorer.ConnectedCapacity(c, c.Param("id"))
	fylvoRespond(c, res, err)
}

// FylvoConnectedUploadChunk takes a chunk of an upload into a connected storage. The
// chunk that completes the upload is answered with the file.
func FylvoConnectedUploadChunk(c *gin.Context, service *explorer.UploadService) {
	res, err := service.ConnectedUploadChunk(c)
	if err != nil {
		// What is left of the body is the server's to throw away, with its own limits.
		c.JSON(200, serializer.Err(c, err))
		c.Abort()
		return
	}
	if res == nil {
		c.JSON(200, serializer.Response{})
		return
	}
	c.JSON(200, serializer.Response{Data: res})
}

// FylvoConnectedUploadState tells where an upload into a connected storage stands.
func FylvoConnectedUploadState(c *gin.Context) {
	res, err := explorer.ConnectedUploadState(c, c.Param("session"))
	fylvoRespond(c, res, err)
}

// FylvoConnectedOfficeState tells the web app whether an editor window can still save.
func FylvoConnectedOfficeState(c *gin.Context) {
	res, err := explorer.ConnectedOfficeState(c, c.Param("session"))
	fylvoRespond(c, res, err)
}

// FylvoConnectedAdmin returns the setup of the providers.
func FylvoConnectedAdmin(c *gin.Context) {
	res, err := fylvo.ConnectedAdmin(c)
	fylvoRespond(c, res, err)
}

// FylvoConnectedAdminSet stores the OAuth client of a provider.
func FylvoConnectedAdminSet(c *gin.Context) {
	service := ParametersFromContext[*fylvo.ConnectedAdminService](c, fylvo.ConnectedAdminParamCtx{})
	res, err := service.Set(c)
	fylvoRespond(c, res, err)
}
