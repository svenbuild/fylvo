//go:build unix

package local

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
)

// takeOver gives a temporary file a second name in the storage, so that nothing has to be copied
// (Fylvo): a ZIP or a download of many gigabytes was read and written once more. Its task removes
// the first name. It reports false where a copy is needed: on another file system, for content that
// is encrypted on the way, if there is something under the name, if the file has other names
// already, or if somebody else would have rights to it, or not have them.
func takeOver(file *fs.UploadRequest, dst string) bool {
	src, ok := file.File.(*os.File)
	if !ok || file.Offset != 0 || file.WrapWriter != nil {
		return false
	}
	// Both in the data folder: a new file inherits the same there (an ACL), unless somebody changed
	// that for the storage alone.
	data := util.DataPath("") + string(filepath.Separator)
	if !strings.HasPrefix(src.Name(), data) || !strings.HasPrefix(dst, data) {
		return false
	}
	folder, err := os.Stat(filepath.Dir(dst))
	if err != nil || folder.Mode()&os.ModeSetgid != 0 {
		return false
	}
	if at, err := src.Seek(0, io.SeekCurrent); err != nil || at != 0 {
		return false
	}
	info, err := src.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o444 != 0o444 {
		return false
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || owner.Nlink != 1 || int(owner.Uid) != os.Geteuid() || int(owner.Gid) != os.Getegid() {
		return false
	}
	// Nobody may do more with it than with a copy, and it is as new as one.
	now := time.Now()
	if src.Chmod(info.Mode().Perm()&Perm) != nil || os.Chtimes(src.Name(), now, now) != nil || os.Link(src.Name(), dst) != nil {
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
