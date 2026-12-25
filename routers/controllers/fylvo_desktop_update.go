package controllers

import (
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/cloudreve/Cloudreve/v4/service/fylvo"
	"github.com/gin-gonic/gin"
)

// desktopReleases is where the published desktop releases are read from; tests replace it.
var desktopReleases = fylvo.DefaultDesktopReleases

// FylvoDesktopLatest tells Fylvo Desktop which version is published for its platform (Fylvo,
// in-app updates).
func FylvoDesktopLatest(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	release, err := desktopReleases().Latest(c.Param("platform"))
	fylvoRespond(c, release, err)
}

// FylvoDesktopPackage sends the published package of a platform, but only under the checksum
// FylvoDesktopLatest named. The app checks size and checksum, and Windows the signature.
func FylvoDesktopPackage(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	release, f, err := desktopReleases().OpenPackage(c.Param("platform"), c.Param("sha256"))
	if err != nil {
		c.JSON(200, serializer.Err(c, err))
		return
	}
	// The file name is checked against [A-Za-z0-9._-] when release.json is read.
	serveRelease(c, f, "application/octet-stream", release.FileName, fylvo.ErrNoDesktopRelease)
}
