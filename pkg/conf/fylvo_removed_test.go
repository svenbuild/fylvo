package conf

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/application/constants"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/stretchr/testify/require"
)

func TestSlaveModeIsRefused(t *testing.T) {
	load := func(mode string) error {
		file := filepath.Join(t.TempDir(), "conf.ini")
		// A server that once was a slave node may still have the section and the overwritten settings.
		require.NoError(t, os.WriteFile(file, []byte("[System]\nMode = "+mode+"\nListen = :5212\n[Slave]\nSecret = short\n"+
			"CallbackTimeout = 20\n[OptionOverwrite]\nthumb_width = 800\n"), 0600))
		_, err := NewIniConfigProvider(file, logging.NewConsoleLogger(logging.LevelError))
		return err
	}

	err := load("slave")
	require.ErrorContains(t, err, "Mode = slave")
	require.ErrorContains(t, err, "Fylvo "+constants.LastVersionWithRemoved)
	require.NoError(t, load("master"))
}
