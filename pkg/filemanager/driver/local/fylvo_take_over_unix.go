//go:build unix

package local

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
)

// takeOver gives a temporary file a second name in the storage, so that nothing has to be copied
// (Fylvo): a ZIP or a download of many gigabytes was read and written once more. Its task removes
// the first name. It reports false, with nothing done, where a copy is needed: on another file
// system, for content that is encrypted on the way, if there is something under the name, or if
// somebody else would own the file.
func takeOver(file *fs.UploadRequest, dst string) bool {
	src, ok := file.File.(*os.File)
	if !ok || file.Offset != 0 || file.WrapWriter != nil {
		return false
	}
	// Both in the data folder: what new files inherit there (a group, an ACL) they have both.
	data := util.DataPath("") + string(filepath.Separator)
	if !strings.HasPrefix(src.Name(), data) || !strings.HasPrefix(dst, data) {
		return false
	}
	if at, err := src.Seek(0, io.SeekCurrent); err != nil || at != 0 {
		return false
	}
	info, err := src.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); !ok || int(owner.Uid) != os.Geteuid() || int(owner.Gid) != os.Getegid() {
		return false
	}
	// Nobody may do more with it than with a copy.
	if src.Chmod(info.Mode().Perm()&Perm) != nil || os.Link(src.Name(), dst) != nil {
		return false
	}
	// The path can lead to something else than the open file.
	if linked, err := os.Lstat(dst); err != nil || !os.SameFile(info, linked) {
		_ = os.Remove(dst)
		return false
	}
	file.Taken(info.Size())
	return true
}
