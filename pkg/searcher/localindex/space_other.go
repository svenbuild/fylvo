//go:build !linux

package localindex

import "math"

// FreeSpace is known on Linux only.
func FreeSpace(string) int64 {
	return math.MaxInt64
}
