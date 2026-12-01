//go:build !linux || !(amd64 || arm64)

package checksums

import "os"

func dropFileCache(*os.File) {}
