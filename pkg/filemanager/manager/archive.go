package manager

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/bodgit/sevenzip"
	"github.com/cloudreve/Cloudreve/v4/application/constants"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs/dbfs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/manager/entitysource"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/klauspost/compress/flate"
	"github.com/samber/lo"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/tools/container/intsets"
)

type (
	ArchivedFile struct {
		Name        string     `json:"name"`
		Size        int64      `json:"size"`
		UpdatedAt   *time.Time `json:"updated_at"`
		IsDirectory bool       `json:"is_directory"`
	}
)

const (
	ArchiveListCacheTTL = 3600 // 1 hour

	// archiveBuffer is how much of a file is read at once for a ZIP (Fylvo).
	archiveBuffer = 256 << 10
)

// errArchiveBroken: an entry of the archive was begun and could not be finished.
var errArchiveBroken = errors.New("archive entry is incomplete")

func init() {
	gob.Register([]ArchivedFile{})
}

var ZipEncodings = map[string]encoding.Encoding{
	"ibm866":            charmap.CodePage866,
	"iso8859_2":         charmap.ISO8859_2,
	"iso8859_3":         charmap.ISO8859_3,
	"iso8859_4":         charmap.ISO8859_4,
	"iso8859_5":         charmap.ISO8859_5,
	"iso8859_6":         charmap.ISO8859_6,
	"iso8859_7":         charmap.ISO8859_7,
	"iso8859_8":         charmap.ISO8859_8,
	"iso8859_8I":        charmap.ISO8859_8I,
	"iso8859_10":        charmap.ISO8859_10,
	"iso8859_13":        charmap.ISO8859_13,
	"iso8859_14":        charmap.ISO8859_14,
	"iso8859_15":        charmap.ISO8859_15,
	"iso8859_16":        charmap.ISO8859_16,
	"koi8r":             charmap.KOI8R,
	"koi8u":             charmap.KOI8U,
	"macintosh":         charmap.Macintosh,
	"windows874":        charmap.Windows874,
	"windows1250":       charmap.Windows1250,
	"windows1251":       charmap.Windows1251,
	"windows1252":       charmap.Windows1252,
	"windows1253":       charmap.Windows1253,
	"windows1254":       charmap.Windows1254,
	"windows1255":       charmap.Windows1255,
	"windows1256":       charmap.Windows1256,
	"windows1257":       charmap.Windows1257,
	"windows1258":       charmap.Windows1258,
	"macintoshcyrillic": charmap.MacintoshCyrillic,
	"gbk":               simplifiedchinese.GBK,
	"gb18030":           simplifiedchinese.GB18030,
	"big5":              traditionalchinese.Big5,
	"eucjp":             japanese.EUCJP,
	"iso2022jp":         japanese.ISO2022JP,
	"shiftjis":          japanese.ShiftJIS,
	"euckr":             korean.EUCKR,
	"utf16be":           unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM),
	"utf16le":           unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM),
}

func (m *manager) ListArchiveFiles(ctx context.Context, uri *fs.URI, entity, zipEncoding, password string) ([]ArchivedFile, error) {
	file, err := m.fs.Get(ctx, uri, dbfs.WithFileEntities(), dbfs.WithRequiredCapabilities(dbfs.NavigatorCapabilityDownloadFile))
	if err != nil {
		return nil, fmt.Errorf("failed to get file: %w", err)
	}

	if file.Type() != types.FileTypeFile {
		return nil, fs.ErrNotSupportedAction.WithError(fmt.Errorf("path %s is not a file", uri))
	}

	// Validate file size
	if m.user.Edges.Group.Settings.DecompressSize > 0 && file.Size() > m.user.Edges.Group.Settings.DecompressSize {
		return nil, fs.ErrFileSizeTooBig.WithError(fmt.Errorf("file size %d exceeds the limit %d", file.Size(), m.user.Edges.Group.Settings.DecompressSize))
	}

	found, targetEntity := fs.FindDesiredEntity(file, entity, m.hasher, nil)
	if !found {
		return nil, fs.ErrEntityNotExist
	}

	var (
		enc encoding.Encoding
		ok  bool
	)
	if zipEncoding != "" {
		enc, ok = ZipEncodings[strings.ToLower(zipEncoding)]
		if !ok {
			return nil, fs.ErrNotSupportedAction.WithError(fmt.Errorf("not supported zip encoding: %s", zipEncoding))
		}
	}

	// Fylvo: a list read with a password is not cached, the password is used only for this call.
	cacheKey := getArchiveListCacheKey(targetEntity.ID(), zipEncoding)
	kv := m.kv
	if password == "" {
		if res, found := kv.Get(cacheKey); found {
			return res.([]ArchivedFile), nil
		}
	}

	es, err := m.GetEntitySource(ctx, 0, fs.WithEntity(targetEntity))
	if err != nil {
		return nil, fmt.Errorf("failed to get entity source: %w", err)
	}

	es.Apply(entitysource.WithContext(ctx))
	defer es.Close()

	var readerFunc func(ctx context.Context, file io.ReaderAt, size int64, textEncoding encoding.Encoding, password string) ([]ArchivedFile, error)
	switch file.Ext() {
	case "zip":
		readerFunc = getZipFileList
	case "7z":
		readerFunc = get7zFileList
	default:
		return nil, fs.ErrNotSupportedAction.WithError(fmt.Errorf("not supported archive format: %s", file.Ext()))
	}

	sr := io.NewSectionReader(es, 0, targetEntity.Size())
	fileList, err := readerFunc(ctx, sr, targetEntity.Size(), enc, password)
	if err != nil {
		return nil, fmt.Errorf("failed to read file list: %w", err)
	}

	if password == "" {
		kv.Set(cacheKey, fileList, ArchiveListCacheTTL)
	}
	return fileList, nil
}

// PrepareArchiveDownload checks that the user may download these files and counts one download of
// the link they belong to (Fylvo). complete refuses what the ZIP would leave out, for a client that
// can pack it itself.
func (m *manager) PrepareArchiveDownload(ctx context.Context, uris []*fs.URI, complete bool) error {
	var link fs.File
	for _, uri := range uris {
		file, err := m.Get(ctx, uri, dbfs.WithRequiredCapabilities(dbfs.NavigatorCapabilityDownloadFile), dbfs.WithNotRoot())
		if err != nil {
			return fmt.Errorf("failed to get file %s: %w", uri, err)
		}
		if err := m.checkArchivable(ctx, file, complete); err != nil {
			return err
		}
		if uri.FileSystem() != constants.FileSystemShare {
			continue
		}
		// One link per ZIP: otherwise the last download of one is used up when the next refuses.
		if link != nil && link.Uri(false).ID("") != uri.ID("") {
			return fs.ErrNotSupportedAction.WithError(errors.New("files of several links in one archive"))
		}
		link = file
	}
	if link != nil {
		if err := m.fs.ExecuteNavigatorHooks(ctx, fs.HookTypeBeforeDownload, link); err != nil {
			return dbfs.ErrShareNotFound.WithError(err)
		}
	}
	return nil
}

func (m *manager) checkArchivable(ctx context.Context, file fs.File, complete bool) error {
	check := func(f fs.File, _ int) error {
		if complete && f.IsSymbolic() {
			return serializer.NewError(serializer.CodeArchiveIncomplete, "Links to shares cannot be packed", nil)
		}
		return nil
	}
	if file.Type() != types.FileTypeFolder {
		return check(file, 0)
	}
	// Visitors of a link, see CreateArchive.
	if file.Uri(false).FileSystem() == constants.FileSystemShare {
		ctx = dbfs.WithBypassOwnerCheck(ctx)
	}
	return m.Walk(ctx, file.Uri(false), intsets.MaxInt, check)
}

func (m *manager) CreateArchive(ctx context.Context, uris []*fs.URI, writer io.Writer, opts ...fs.Option) (int, error) {
	o := newOption()
	for _, opt := range opts {
		opt.Apply(o)
	}

	failed := 0
	// Fylvo: to tell a running upload from an empty file.
	ctx = context.WithValue(ctx, inventory.LoadFileMetadata{}, true)

	// List all top level files
	files := make([]fs.File, 0, len(uris))
	for _, uri := range uris {
		file, err := m.Get(ctx, uri, dbfs.WithFileEntities(), dbfs.WithRequiredCapabilities(dbfs.NavigatorCapabilityDownloadFile), dbfs.WithNotRoot())
		if err != nil {
			return 0, fmt.Errorf("failed to get file %s: %w", uri, err)
		}

		files = append(files, file)
	}

	zipWriter := zip.NewWriter(writer)
	packer := &zipPacker{idle: map[int]*flate.Writer{}}
	zipWriter.RegisterCompressor(zip.Deflate, packer.open)
	// Fylvo: a download that failed must not end like a complete ZIP.
	if !o.ArchiveDownload {
		defer zipWriter.Close()
	}

	var compressed int64
	// Fylvo: of a ZIP sent to a person, what could not be read. It is named inside the ZIP. A file
	// that breaks off midway ends the download: a ZIP with half a file must not look complete.
	var missing []string
	skip := func(name string, err error) error {
		failed++
		m.l.Warning("Failed to compress %s: %s, skipping it...", name, err)
		if o.ArchiveDownload && (errors.Is(err, errArchiveBroken) || errors.Is(err, dbfs.ErrFileCountLimitedReached) || ctx.Err() != nil) {
			return err
		}
		missing = append(missing, name)
		return nil
	}

	taken := make(map[string]bool)
	included := make([]fs.File, 0, len(files))
	for _, file := range files {
		included = append(included, file)
		if file.Type() == types.FileTypeFile {
			if err := m.compressFileToArchive(ctx, "/", file, zipWriter, packer, o.ArchiveCompression, o.DryRun, taken); err != nil {
				included = included[:len(included)-1]
				if err := skip(file.DisplayName(), err); err != nil {
					return failed, err
				}
			}

			compressed += file.Size()
			if o.ProgressFunc != nil {
				o.ProgressFunc(compressed, file.Size(), 0)
			}

			if o.MaxArchiveSize > 0 && compressed > o.MaxArchiveSize {
				return 0, fs.ErrArchiveSrcSizeTooBig
			}

		} else {
			// Fylvo: a folder counts as downloaded when something of it is in the ZIP.
			written := 0
			// Fylvo: visitors of a link may not walk its folders. For the ZIP they download they
			// may: the folder itself was opened above, with the right to download from it.
			walkCtx := ctx
			if o.ArchiveDownload && file.Uri(false).FileSystem() == constants.FileSystemShare {
				walkCtx = dbfs.WithBypassOwnerCheck(ctx)
			}
			if err := m.Walk(walkCtx, file.Uri(false), intsets.MaxInt, func(f fs.File, level int) error {
				if f.Type() == types.FileTypeFolder || f.IsSymbolic() {
					if f.IsSymbolic() && o.ArchiveDownload {
						missing = append(missing, path.Join(strings.TrimPrefix(f.Uri(false).Dir(), file.Uri(false).Dir()), f.DisplayName()))
					}
					return nil
				}
				if err := m.compressFileToArchive(ctx, strings.TrimPrefix(f.Uri(false).Dir(),
					file.Uri(false).Dir()), f, zipWriter, packer, o.ArchiveCompression, o.DryRun, taken); err != nil {
					parent := strings.TrimPrefix(f.Uri(false).Dir(), file.Uri(false).Dir())
					if err := skip(path.Join(parent, f.DisplayName()), err); err != nil {
						return err
					}
				} else {
					written++
				}

				compressed += f.Size()
				if o.ProgressFunc != nil {
					o.ProgressFunc(compressed, f.Size(), 0)
				}

				if o.MaxArchiveSize > 0 && compressed > o.MaxArchiveSize {
					return fs.ErrArchiveSrcSizeTooBig
				}

				return nil
			}); err != nil {
				if err := skip(file.DisplayName(), err); err != nil {
					return failed, err
				}
			}
			if written == 0 {
				included = included[:len(included)-1]
			}
		}
	}

	if o.ArchiveDownload && len(missing) > 0 {
		name := "_MISSING.txt"
		for lo.ContainsBy(included, func(f fs.File) bool { return strings.EqualFold(f.DisplayName(), name) }) {
			name = "_" + name
		}
		w, err := zipWriter.Create(name)
		if err != nil {
			return failed, err
		}
		if _, err := io.WriteString(w, "These files could not be read and are missing:\n\n"+strings.Join(missing, "\n")+"\n"); err != nil {
			return failed, err
		}
	}

	// Fylvo: a guest of a link downloaded a ZIP, see the share navigator. Logged once the ZIP
	// is complete, for what is in it.
	if o.ArchiveDownload {
		if err := zipWriter.Close(); err != nil {
			return failed, err
		}
		for _, file := range included {
			if err := m.fs.ExecuteNavigatorHooks(ctx, fs.HookTypeDownloadLink, file); err != nil {
				m.l.Warning("Failed to execute navigator hooks: %s", err)
			}
		}
	}

	return failed, nil
}

// zipEntryName is relative: some programs refuse archives with absolute names. A name that is taken
// (the same one from two folders) gets a number, compared without regard to case as on Windows.
func zipEntryName(parent string, file fs.File, taken map[string]bool) string {
	name := strings.TrimPrefix(path.Join(parent, file.DisplayName()), "/")
	ext := path.Ext(name)
	res := name
	for n := 2; taken[strings.ToLower(res)]; n++ {
		res = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), n, ext)
	}
	taken[strings.ToLower(res)] = true
	return filepath.FromSlash(res)
}

// zipPacker packs the entries of one ZIP, one after the other (Fylvo). The packer of the standard
// library takes as long for a video, which does not get smaller, as for a text.
type zipPacker struct {
	level int
	idle  map[int]*flate.Writer
}

func (p *zipPacker) open(w io.Writer) (io.WriteCloser, error) {
	if packer := p.idle[p.level]; packer != nil {
		packer.Reset(w)
		return packer, nil
	}
	packer, err := flate.NewWriter(w, p.level)
	if err == nil {
		p.idle[p.level] = packer
	}
	return packer, err
}

func (m *manager) compressFileToArchive(ctx context.Context, parent string, file fs.File, zipWriter *zip.Writer, packer *zipPacker,
	compression bool, dryrun fs.CreateArchiveDryRunFunc, taken map[string]bool) error {
	// Fylvo: an empty file may have no content on the server.
	if file.Size() == 0 && dryrun == nil {
		if file.Metadata()[dbfs.MetadataUploadNewFile] != "" {
			return errors.New("the file is still being uploaded")
		}
		_, err := zipWriter.CreateHeader(&zip.FileHeader{
			Name: zipEntryName(parent, file, taken), Modified: file.UpdatedAt(),
		})
		if err != nil {
			return fmt.Errorf("%w: header of %s: %w", errArchiveBroken, file.Uri(false), err)
		}
		return nil
	}

	es, err := m.GetEntitySource(ctx, file.PrimaryEntityID())
	if err != nil {
		return fmt.Errorf("failed to get entity source for file %s: %w", file.Uri(false), err)
	}
	defer es.Close()

	zipName := zipEntryName(parent, file, taken)
	if dryrun != nil {
		dryrun(zipName, es.Entity())
		return nil
	}

	// Fylvo: a file that cannot be read is noticed before its entry is begun.
	es.Apply(entitysource.WithContext(ctx))
	content := bufio.NewReaderSize(es, int(min(max(file.Size(), 4<<10), archiveBuffer)))
	if _, err := content.Peek(1); err != nil {
		return fmt.Errorf("failed to read file %s: %w", file.Uri(false), err)
	}

	m.l.Debug("Compressing %s to archive...", file.Uri(false))
	header := &zip.FileHeader{
		Name:               zipName,
		Modified:           file.UpdatedAt(),
		UncompressedSize64: uint64(file.Size()),
	}

	if !compression {
		header.Method = zip.Store
	} else {
		header.Method = zip.Deflate
		head, _ := content.Peek(32 << 10)
		packer.level = util.PackLevel(head)
	}

	writer, err := zipWriter.CreateHeader(header)
	if err != nil {
		return fmt.Errorf("%w: header of %s: %w", errArchiveBroken, file.Uri(false), err)
	}

	written, err := io.Copy(writer, content)
	if err == nil && written < es.Entity().Size() {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		return fmt.Errorf("%w: %s: %w", errArchiveBroken, file.Uri(false), err)
	}
	return nil
}

func getZipFileList(ctx context.Context, file io.ReaderAt, size int64, textEncoding encoding.Encoding, _ string) ([]ArchivedFile, error) {
	zr, err := zip.NewReader(file, size)
	if err != nil {
		return nil, fmt.Errorf("failed to create zip reader: %w", err)
	}

	fileList := make([]ArchivedFile, 0, len(zr.File))
	for _, f := range zr.File {
		hdr := f.FileHeader
		if hdr.NonUTF8 && textEncoding != nil {
			dec := textEncoding.NewDecoder()
			filename, err := dec.String(hdr.Name)
			if err == nil {
				hdr.Name = filename
			}
			if hdr.Comment != "" {
				comment, err := dec.String(hdr.Comment)
				if err == nil {
					hdr.Comment = comment
				}
			}
		}

		info := f.FileInfo()
		modTime := info.ModTime()
		fileList = append(fileList, ArchivedFile{
			Name:        util.FormSlash(hdr.Name),
			Size:        info.Size(),
			UpdatedAt:   &modTime,
			IsDirectory: info.IsDir(),
		})
	}
	return fileList, nil
}

// Fylvo: a 7z archive packed with encrypted file names cannot be listed without its password.
var (
	ErrArchiveEncrypted     = serializer.NewError(serializer.CodeArchiveEncrypted, "The archive is encrypted", nil)
	ErrArchiveWrongPassword = serializer.NewError(serializer.CodeArchiveWrongPassword, "The archive password is wrong", nil)
)

func get7zFileList(ctx context.Context, file io.ReaderAt, size int64, extEncoding encoding.Encoding, password string) ([]ArchivedFile, error) {
	zr, err := sevenzip.NewReaderWithPassword(file, size, password)
	if err != nil {
		// Without the right password the reader only fails with a decoding error, the same as
		// for a damaged file. Only the header tells the two apart.
		if sevenZipHeaderEncrypted(file, size) {
			if password == "" {
				return nil, ErrArchiveEncrypted.WithError(err)
			}
			return nil, ErrArchiveWrongPassword.WithError(err)
		}
		return nil, fmt.Errorf("failed to create 7z reader: %w", err)
	}

	fileList := make([]ArchivedFile, 0, len(zr.File))
	for _, f := range zr.File {
		info := f.FileInfo()
		modTime := info.ModTime()
		fileList = append(fileList, ArchivedFile{
			Name:        util.FormSlash(f.Name),
			Size:        info.Size(),
			UpdatedAt:   &modTime,
			IsDirectory: info.IsDir(),
		})
	}
	return fileList, nil
}

// sevenZipHeaderEncrypted tells whether the file list of a 7z archive is packed encrypted
// (7z a -mhe=on): the header at the end is an encoded header whose coder is AES.
func sevenZipHeaderEncrypted(file io.ReaderAt, size int64) bool {
	const (
		startHeaderSize = 32
		maxHeaderSize   = 1 << 16
		encodedHeaderID = 0x17
	)
	var start [startHeaderSize]byte
	if _, err := file.ReadAt(start[:], 0); err != nil || !bytes.HasPrefix(start[:], []byte{'7', 'z', 0xBC, 0xAF, 0x27, 0x1C}) {
		return false
	}
	offset := int64(binary.LittleEndian.Uint64(start[12:20]))
	length := int64(binary.LittleEndian.Uint64(start[20:28]))
	if offset < 0 || length <= 0 || length > maxHeaderSize || startHeaderSize+offset+length > size {
		return false
	}
	header := make([]byte, length)
	if _, err := file.ReadAt(header, startHeaderSize+offset); err != nil {
		return false
	}
	// 06 F1 07 01 is the ID of the AES coder.
	return header[0] == encodedHeaderID && bytes.Contains(header, []byte{0x06, 0xF1, 0x07, 0x01})
}

func getArchiveListCacheKey(entity int, encoding string) string {
	return fmt.Sprintf("archive_list_%d_%s", entity, encoding)
}
