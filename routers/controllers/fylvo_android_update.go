package controllers

import (
	"fmt"
	"net/http"
	"os"

	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/cloudreve/Cloudreve/v4/service/fylvo"
	"github.com/gin-gonic/gin"
)

// androidReleases is where the published Android release is read from; tests replace it.
var androidReleases = fylvo.DefaultAndroidReleases

// FylvoAndroidLatest tells the Android app which version is published (Fylvo, in-app updates).
func FylvoAndroidLatest(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	release, err := androidReleases().Latest()
	fylvoRespond(c, release, err)
}

// FylvoAndroidApk sends the published APK, but only under the checksum FylvoAndroidLatest
// named. The app checks size, checksum, package and signer before it opens the installer, and
// Android installs it only over an app signed with the same key.
func FylvoAndroidApk(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	release, f, err := androidReleases().OpenApk(c.Param("sha256"))
	if err != nil {
		c.JSON(200, serializer.Err(c, err))
		return
	}
	serveRelease(c, f, "application/vnd.android.package-archive", fmt.Sprintf("fylvo-%d.apk", release.VersionCode), fylvo.ErrNoAndroidRelease)
}

// serveRelease sends the file of a release and closes it. gone is the answer when it cannot be read.
func serveRelease(c *gin.Context, f *os.File, contentType, name string, gone error) {
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		c.JSON(200, serializer.Err(c, gone))
		return
	}
	h := c.Writer.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Disposition", `attachment; filename="`+name+`"`)
	http.ServeContent(c.Writer, c.Request, "", info.ModTime(), f)
}
