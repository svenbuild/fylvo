package thumb

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/manager/entitysource"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/stretchr/testify/require"
)

type rawSettings struct {
	setting.Provider
	temp, dcraw string
}

func (s rawSettings) LibRawThumbExts(context.Context) []string { return []string{"arw"} }
func (s rawSettings) LibRawThumbMaxSize(context.Context) int64 { return 100 }
func (s rawSettings) LibRawThumbPath(context.Context) string   { return s.dcraw }
func (s rawSettings) TempPath(context.Context) string          { return s.temp }

type rawEntity struct{ fs.Entity }

func (rawEntity) Size() int64 { return 3 }

type rawSource struct {
	entitysource.EntitySource
	io.Reader
}

func (s rawSource) Entity() fs.Entity          { return rawEntity{} }
func (s rawSource) Read(p []byte) (int, error) { return s.Reader.Read(p) }

// A picture dcraw cannot read leaves nothing behind in the temp folder. A good one stays until the
// next generator has read it.
func TestLibRawCleansUp(t *testing.T) {
	bin := t.TempDir()
	good := filepath.Join(bin, "dcraw")
	require.NoError(t, os.WriteFile(good, []byte("#!/bin/sh\necho jpg > \"$2.thumb.jpg\"\n"), 0o700))
	for dcraw, works := range map[string]bool{"false": false, good: true} {
		temp := t.TempDir()
		g := NewLibRawGenerator(logging.NewConsoleLogger(logging.LevelError), rawSettings{temp: temp, dcraw: dcraw})
		res, err := g.Generate(context.Background(), rawSource{Reader: strings.NewReader("raw")}, "arw", nil)
		require.Equal(t, works, err == nil, "%v", err)
		if works {
			require.FileExists(t, res.Path)
			for _, cleanup := range res.Cleanup {
				cleanup()
			}
		}
		left, err := os.ReadDir(filepath.Join(temp, "thumb"))
		require.NoError(t, err)
		require.Empty(t, left)
	}
}
