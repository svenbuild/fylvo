package util

import "github.com/klauspost/compress"

const (
	// packWell packs as small as level 6 of the standard library does.
	packWell = 8
	// packQuick passes on what does not get smaller, at gigabytes per second.
	packQuick = 6
)

// PackLevel chooses the level for the packers of klauspost/compress by the first bytes of what is
// to be packed: a video, a photo or an archive is packed already. No name or type is asked, those
// can be wrong or missing.
func PackLevel(head []byte) int {
	if len(head) >= 4<<10 && compress.Estimate(head) < 0.2 {
		return packQuick
	}
	return packWell
}
