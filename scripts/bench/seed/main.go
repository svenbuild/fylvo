// Command seed fills the SQLite database of a Fylvo server with the rows of a large account, to measure
// how the server behaves with many files. The server has to have run once (so the schema is there), an
// account has to be registered, and the server has to be stopped again. The rows are the same on every
// run (fixed seed). The content of the files is not on the disk, except for the thumbnails of the first
// photos of the folder "Camera".
//
// Usage: go run ./scripts/bench/seed -db <data folder>/fylvo.db [-files 100000] [-trash 200] [-data <data folder>]
package main

import (
	"bytes"
	"database/sql"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"log"
	"math/rand"
	"os"
	"path/filepath"
	"time"

	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
)

const (
	fileType   = int(types.FileTypeFile)
	folderType = int(types.FileTypeFolder)
	version    = int(types.EntityTypeVersion)
	thumbnail  = int(types.EntityTypeThumbnail)
)

var start = time.Date(2019, 1, 1, 8, 0, 0, 0, time.UTC)

type seeder struct {
	tx                                 *sql.Tx
	random                             *rand.Rand
	owner, policy                      int
	nextFile, nextEntity               int
	file, entity, link, meta, activity *sql.Stmt
	storage                            int64
}

func main() {
	dbFile := flag.String("db", "", "SQLite file of the stopped server")
	files := flag.Int("files", 100000, "how many files the account gets")
	trash := flag.Int("trash", 200, "how many files are in the trash")
	data := flag.String("data", "", "data folder, for the thumbnails that are on the disk")
	flag.Parse()
	if *dbFile == "" {
		log.Fatal("-db is missing")
	}
	if err := seed(*dbFile, *data, *files, *trash); err != nil {
		log.Fatal(err)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		log.Fatal(err)
	}
	return v
}

func seed(dbFile, data string, files, trash int) error {
	db, err := sql.Open("sqlite3", dbFile)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	s := &seeder{tx: tx, random: rand.New(rand.NewSource(1))}
	count := func(query string, args ...any) (n int) {
		if err := tx.QueryRow(query, args...).Scan(&n); err != nil {
			log.Fatalf("%s: %s", query, err)
		}
		return n
	}
	s.owner = count("SELECT id FROM users ORDER BY id LIMIT 1")
	s.policy = count("SELECT id FROM storage_policies ORDER BY id LIMIT 1")
	s.nextFile = count("SELECT COALESCE(MAX(id), 0) + 1 FROM files")
	s.nextEntity = count("SELECT COALESCE(MAX(id), 0) + 1 FROM entities")
	s.file = must(tx.Prepare("INSERT INTO files (id, created_at, updated_at, type, name, owner_id, size, primary_entity, file_children, is_symbolic, storage_policy_files) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, false, ?)"))
	s.entity = must(tx.Prepare("INSERT INTO entities (id, created_at, updated_at, type, source, size, reference_count, storage_policy_entities, created_by, recycle_options) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, NULL)"))
	s.link = must(tx.Prepare("INSERT INTO file_entities (file_id, entity_id) VALUES (?, ?)"))
	s.meta = must(tx.Prepare("INSERT INTO metadata (created_at, updated_at, name, value, file_id, is_public) VALUES (?, ?, ?, ?, ?, ?)"))
	s.activity = must(tx.Prepare("INSERT INTO activities (created_at, type, user_id, owner_id, file_id, parent_id, content) VALUES (?, ?, ?, ?, ?, ?, '{}')"))

	var root any
	if n := count("SELECT COUNT(*) FROM files WHERE file_children IS NULL AND name = '' AND owner_id = ?", s.owner); n == 0 {
		root = s.folder(nil, inventory.RootFolderName)
	} else {
		root = count("SELECT id FROM files WHERE file_children IS NULL AND name = '' AND owner_id = ?", s.owner)
	}

	// 30 % photos in a folder per month and 10 % in one folder, 20 % in one large folder, 40 % documents in a deep tree.
	photos := s.folder(root, "Photos")
	for i := 0; i < 96; i++ {
		month := s.folder(photos, fmt.Sprintf("%d-%02d", 2019+i/12, i%12+1))
		for j := 0; j < files*30/100/96; j++ {
			s.photo(month, fmt.Sprintf("IMG_%04d%02d_%05d.jpg", 2019+i/12, i%12+1, j))
		}
	}
	camera := s.folder(root, "Camera")
	for i := 0; i < files*10/100; i++ {
		thumb := s.photo(camera, fmt.Sprintf("DSC_%05d.jpg", i))
		if data != "" && i < camerasOnDisk {
			if err := os.MkdirAll(filepath.Join(data, "uploads", "1"), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(data), filepath.FromSlash(source(thumb, thumbnail))), picture(i), 0o644); err != nil {
				return err
			}
			must(tx.Exec("UPDATE entities SET size = ? WHERE id = ?", len(picture(i)), thumb))
		}
	}
	large := s.folder(root, "Large")
	for i := 0; i < 20; i++ {
		s.folder(large, fmt.Sprintf("folder-%02d", i))
	}
	for i := 0; i < files*20/100; i++ {
		s.document(large, i)
	}
	// Three levels of 12 folders each.
	documents := s.folder(root, "Documents")
	var leaves []int
	for a := 0; a < 12; a++ {
		first := s.folder(documents, fmt.Sprintf("Project %02d", a))
		for b := 0; b < 12; b++ {
			second := s.folder(first, fmt.Sprintf("Part %02d", b))
			for c := 0; c < 12; c++ {
				leaves = append(leaves, s.folder(second, fmt.Sprintf("Chapter %02d", c)))
			}
		}
	}
	for i := 0; i < files*40/100; i++ {
		s.document(leaves[s.random.Intn(len(leaves))], i)
	}
	for i := 0; i < trash; i++ {
		id := s.document(nil, i)
		now := start
		for name, value := range map[string]string{
			"sys:restore_uri":           fmt.Sprintf("cloudreve://my/Documents/old-%06d.txt", i),
			"sys:expected_collect_time": fmt.Sprint(time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC).Unix()),
		} {
			must(s.meta.Exec(now, now, name, value, id, true))
		}
	}
	// Folders others share with the account.
	for i := 0; i < 5; i++ {
		id := s.folder(root, fmt.Sprintf("Shared %d", i))
		must(tx.Exec("UPDATE files SET is_symbolic = true WHERE id = ?", id))
	}
	must(tx.Exec("UPDATE users SET storage = ? WHERE id = ?", s.storage, s.owner))
	if err := tx.Commit(); err != nil {
		return err
	}
	fmt.Printf("%d files and folders, %d versions and thumbnails\n", s.nextFile-1, s.nextEntity-1)
	return nil
}

func (s *seeder) folder(parent any, name string) int {
	return s.insert(parent, name, folderType, 0, nil)
}

func (s *seeder) insert(parent any, name string, fileType int, size int64, entity any) int {
	id := s.nextFile
	s.nextFile++
	at := start.Add(time.Duration(s.random.Int63n(int64(7 * 365 * 24 * time.Hour)))).Truncate(time.Millisecond)
	must(s.file.Exec(id, at, at, fileType, name, s.owner, size, entity, parent, s.policy))
	must(s.activity.Exec(at, 1, s.owner, s.owner, id, parent))
	if id%5000 == 0 {
		must(s.activity.Exec(at, 30, s.owner, s.owner, nil, nil)) // a sign-in now and then
	}
	return id
}

func (s *seeder) stored(file, kind int, size int64) int {
	id := s.nextEntity
	s.nextEntity++
	must(s.entity.Exec(id, start, start, kind, source(id, kind), size, s.policy, s.owner))
	must(s.link.Exec(file, id))
	s.storage += size
	return id
}

func (s *seeder) document(parent any, i int) int {
	kinds := []string{"pdf", "docx", "xlsx", "txt", "md", "zip"}
	words := []string{"Invoice", "Report", "Notes", "Contract", "Plan", "Minutes", "Letter", "Budget"}
	size := s.random.Int63n(4 << 20)
	id := s.insert(parent, fmt.Sprintf("%s %06d.%s", words[s.random.Intn(len(words))], i, kinds[s.random.Intn(len(kinds))]), fileType, size, s.nextEntity)
	s.stored(id, version, size)
	return id
}

func source(entity, kind int) string { return fmt.Sprintf("data/uploads/1/%d_%d", entity, kind) }

const camerasOnDisk = 2000

// picture is a small JPEG in a color of its own.
func picture(i int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 400, 300))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{uint8(i * 37), uint8(i * 91), uint8(i * 13), 255}), image.Point{}, draw.Src)
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		log.Fatal(err)
	}
	return b.Bytes()
}

// photo returns the entity of its thumbnail.
func (s *seeder) photo(parent any, name string) int {
	size := 1<<20 + s.random.Int63n(5<<20)
	id := s.insert(parent, name, fileType, size, s.nextEntity)
	s.stored(id, version, size)
	thumb := s.stored(id, thumbnail, 20000+s.random.Int63n(20000))
	for name, value := range map[string]string{
		"exif:camera_make": "Camera", "exif:camera_model": fmt.Sprintf("Model %d", s.random.Intn(5)),
		"exif:des": "", "exif:iso": fmt.Sprint(100 << s.random.Intn(6)), "exif:x": "4000", "exif:y": "3000",
		"exif:taken_at": start.Add(time.Duration(s.random.Int63n(int64(7 * 365 * 24 * time.Hour)))).Format(time.RFC3339),
	} {
		must(s.meta.Exec(start, start, name, value, id, true))
	}
	if s.random.Intn(50) == 0 {
		must(s.meta.Exec(start, start, "tag:holiday", "#2ec4b6", id, true))
	}
	return thumb
}
