package fylvo

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// Fylvo: the apps that came with the server and those published into the data folder.

func TestTheNewerAndroidReleaseIsOffered(t *testing.T) {
	data, bundled := t.TempDir(), t.TempDir()
	releases := NewAndroidReleases(data, bundled)
	offered := func() int {
		r, err := releases.Latest()
		require.NoError(t, err)
		return r.VersionCode
	}

	_, err := releases.Latest()
	require.ErrorIs(t, err, ErrNoAndroidRelease)

	first := publish(t, bundled, 5, []byte("apk v5"))
	require.Equal(t, 5, offered())
	publish(t, data, 4, []byte("apk v4"))
	require.Equal(t, 5, offered())
	published := publish(t, data, 5, []byte("another apk v5"))
	r, err := releases.Latest()
	require.NoError(t, err)
	require.Equal(t, published, r.SHA256, "of equal versions the published one")
	newest := publish(t, data, 6, []byte("apk v6"))
	r, err = releases.Latest()
	require.NoError(t, err)
	require.Equal(t, 6, r.VersionCode)
	require.Equal(t, newest, r.SHA256)

	// Only the offered one is served.
	for _, old := range []string{first, published} {
		_, _, err = releases.OpenApk(old)
		require.ErrorIs(t, err, ErrNoAndroidRelease)
	}

	// What is broken in one folder does not hide the other, however new it claims to be.
	writeJSON(t, data, `{"version_code":9,"version_name":"9","sha256":"`+first+`","size":6}`)
	require.Equal(t, 5, offered())
	_, f, err := releases.OpenApk(first)
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

func TestAFileIsCheckedInEachFolder(t *testing.T) {
	data, bundled := t.TempDir(), t.TempDir()
	hash := publish(t, bundled, 5, []byte("apk v5"))
	releases := NewAndroidReleases(data, bundled)
	_, err := releases.Latest()
	require.NoError(t, err)

	// The same name and size in the other folder, with other content.
	publish(t, data, 5, []byte("apk v5"))
	require.NoError(t, os.WriteFile(filepath.Join(data, hash+".apk"), []byte("APK V5"), 0644))
	_, f, err := releases.OpenApk(hash)
	require.NoError(t, err)
	content := make([]byte, 6)
	_, err = f.Read(content)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	require.Equal(t, "apk v5", string(content))
}

func TestTheNewerDesktopReleaseIsOffered(t *testing.T) {
	data, bundled := t.TempDir(), t.TempDir()
	releases := NewDesktopReleases(data, bundled)
	publishDesktop(t, bundled, "windows-x64", "0.10.0.0", []byte("msix 10"))
	for published, want := range map[string]string{"0.9.1": "0.10.0.0", "0.10": "0.10", "0.10.0.1": "0.10.0.1", "1": "1"} {
		publishDesktop(t, data, "windows-x64", published, []byte("msix "+published))
		r, err := releases.Latest("windows-x64")
		require.NoError(t, err)
		require.Equal(t, want, r.Version)
	}
	_, err := releases.Latest("linux-x64-deb")
	require.True(t, errors.Is(err, ErrNoDesktopRelease))
}
