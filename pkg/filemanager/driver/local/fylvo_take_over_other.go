//go:build !unix

package local

import "github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"

// takeOver: Windows does not remove one name of a file while somebody reads it under another.
func takeOver(*fs.UploadRequest, string) bool {
	return false
}
