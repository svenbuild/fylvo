package thumb

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/manager/entitysource"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/gofrs/uuid"
)

func NewLibRawGenerator(l logging.Logger, settings setting.Provider) *LibRawGenerator {
	return &LibRawGenerator{l: l, settings: settings}
}

type LibRawGenerator struct {
	l        logging.Logger
	settings setting.Provider
}

func (l *LibRawGenerator) Generate(ctx context.Context, es entitysource.EntitySource, ext string, previous *Result) (*Result, error) {
	if !util.IsInExtensionListExt(l.settings.LibRawThumbExts(ctx), ext) {
		return nil, fmt.Errorf("unsupported video format: %w", ErrPassThrough)
	}

	if es.Entity().Size() > l.settings.LibRawThumbMaxSize(ctx) {
		return nil, fmt.Errorf("file is too big: %w", ErrPassThrough)
	}

	// If download/copy files to temp folder
	tempFolder := filepath.Join(
		util.DataPath(l.settings.TempPath(ctx)),
		"thumb",
		fmt.Sprintf("libraw_%s", uuid.Must(uuid.NewV4()).String()),
	)
	tempInputFileName := fmt.Sprintf("libraw_%s.%s", uuid.Must(uuid.NewV4()).String(), ext)
	tempPath := filepath.Join(tempFolder, tempInputFileName)
	tempInputFile, err := util.CreatNestedFile(tempPath)
	if err != nil {
		return nil, fmt.Errorf("failed to create temp file: %w", err)
	}

	// Fylvo: the folder stays only for the next generator, which reads the picture in it.
	cleanup := func() { _ = os.RemoveAll(tempFolder) }
	done := false
	defer func() {
		if !done {
			cleanup()
		}
	}()
	defer os.Remove(tempPath)
	defer tempInputFile.Close()

	if _, err = io.Copy(tempInputFile, es); err != nil {
		return &Result{Path: tempPath}, fmt.Errorf("failed to write input file: %w", err)
	}

	tempInputFile.Close()

	cmd := exec.CommandContext(ctx,
		l.settings.LibRawThumbPath(ctx), "-e", tempPath)

	// Redirect IO
	var dcrawErr bytes.Buffer
	cmd.Stderr = &dcrawErr

	if err := cmd.Run(); err != nil {
		l.l.Warning("Failed to invoke dcraw: %s", dcrawErr.String())
		return &Result{Path: tempPath}, fmt.Errorf("failed to invoke dcraw: %w, raw output: %s", err, dcrawErr.String())
	}

	done = true
	return &Result{
		Path: filepath.Join(
			tempFolder,
			tempInputFileName+".thumb.jpg",
		),
		Continue: true,
		Cleanup:  []func(){cleanup},
	}, nil
}

func (l *LibRawGenerator) Priority() int {
	return 50
}

func (l *LibRawGenerator) Enabled(ctx context.Context) bool {
	return l.settings.LibRawThumbGeneratorEnabled(ctx)
}
