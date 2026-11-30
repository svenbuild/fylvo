package fylvo

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
)

// Shared part of the in-app updates (Android and desktop). A publish script writes into one
// folder per app (and platform):
//   - the file, named after its SHA-256: <sha256><ext>. A published file is never changed.
//   - release.json, written last and in one step. Its fields depend on the app, but every
//     release names the checksum and size of its file.
//
// The same layout comes with the server: the image holds the apps of its release (bundledApps). Of
// the two, the newer release is offered.
//
// The server only reads them. A file is served only when it is the one release.json names and
// its size and checksum match, so an app never gets a version number paired with another file.
const releaseFile = "release.json"

// bundledApps is the folder next to the server with the apps of its release. It is optional.
const bundledApps = "apps"

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// releaseInfo is what every release.json provides.
type releaseInfo interface {
	checksum() string
	fileSize() int64
	// valid checks the app specific fields.
	valid() bool
	// version is compared part by part, a missing part counts as 0.
	version() []int
}

// releaseStore reads the published release, the newest one of its folders. It remembers which
// files it has checked, so the checksum of a file is computed only once.
type releaseStore[T releaseInfo] struct {
	dirs     []string
	ext      string
	maxSize  int64
	notFound error

	mu       sync.Mutex
	verified map[string]bool // path of <sha256><ext> -> the file had exactly this checksum
}

func newReleaseStore[T releaseInfo](dirs []string, ext string, maxSize int64, notFound error) *releaseStore[T] {
	return &releaseStore[T]{dirs: dirs, ext: ext, maxSize: maxSize, notFound: notFound, verified: map[string]bool{}}
}

// latest returns the published release, or notFound when there is none or it does not match
// its file.
func (s *releaseStore[T]) latest() (T, error) {
	r, f, err := s.open()
	if err == nil {
		f.Close()
	}
	return r, err
}

// openFile opens the file of the published release, but only when its checksum is sha256 (the
// one the app was told by latest). The caller closes the file.
func (s *releaseStore[T]) openFile(sha256 string) (T, *os.File, error) {
	r, f, err := s.open()
	if err != nil {
		return r, nil, err
	}
	if r.checksum() != sha256 {
		f.Close()
		var none T
		return none, nil, s.notFound
	}
	return r, f, nil
}

// open opens the newest release; of equal versions the one of the first folder. A folder without
// a valid release does not keep the others from being used.
func (s *releaseStore[T]) open() (T, *os.File, error) {
	var (
		newest  T
		file    *os.File
		failure = s.notFound
	)
	for _, dir := range s.dirs {
		r, f, err := s.openIn(dir)
		switch {
		case err != nil:
			if !errors.Is(err, s.notFound) {
				failure = err
			}
		case file != nil && compareVersions(r.version(), newest.version()) <= 0:
			f.Close()
		default:
			if file != nil {
				file.Close()
			}
			newest, file = r, f
		}
	}
	if file == nil {
		return newest, nil, failure
	}
	return newest, file, nil
}

func compareVersions(a, b []int) int {
	part := func(v []int, i int) int {
		if i < len(v) {
			return v[i]
		}
		return 0
	}
	for i := range max(len(a), len(b)) {
		if c := cmp.Compare(part(a, i), part(b, i)); c != 0 {
			return c
		}
	}
	return 0
}

func (s *releaseStore[T]) openIn(dir string) (T, *os.File, error) {
	var none T
	raw, err := os.ReadFile(filepath.Join(dir, releaseFile))
	if err != nil {
		return none, nil, s.notFound
	}
	var r T
	if err := json.Unmarshal(raw, &r); err != nil || !r.valid() || !sha256Hex.MatchString(r.checksum()) ||
		r.fileSize() <= 0 || r.fileSize() > s.maxSize {
		return none, nil, s.notFound
	}

	// The name is built from the checked hex checksum only, so it cannot leave the folder.
	path := filepath.Join(dir, r.checksum()+s.ext)
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return none, nil, s.notFound
	}
	f, err := os.Open(path)
	if err != nil {
		return none, nil, s.notFound
	}
	if info, err := f.Stat(); err != nil || info.Size() != r.fileSize() {
		f.Close()
		return none, nil, s.notFound
	}
	if ok, err := s.check(f, path, r.checksum()); err != nil || !ok {
		f.Close()
		if err != nil {
			return none, nil, serializer.NewError(serializer.CodeIOFailed, "Failed to read the release", err)
		}
		return none, nil, s.notFound
	}
	return r, f, nil
}

// check tells whether the open file at path has the checksum want, and leaves it at the start.
func (s *releaseStore[T]) check(f *os.File, path, want string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.verified[path] {
		return true, nil
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return false, fmt.Errorf("rewind the file: %w", err)
	}
	if hex.EncodeToString(h.Sum(nil)) != want {
		return false, nil
	}
	s.verified[path] = true
	return true, nil
}
