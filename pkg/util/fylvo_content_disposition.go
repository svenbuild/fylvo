package util

import (
	"net/url"
	"strings"
)

// AttachmentHeader is the Content-Disposition of a download with this file name (RFC 6266):
// names that are not plain ASCII also come percent-encoded.
func AttachmentHeader(name string) string {
	ascii := strings.Map(func(r rune) rune {
		if r < 32 || r > 126 || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	header := `attachment; filename="` + ascii + `"`
	if ascii != name {
		header += "; filename*=UTF-8''" + strings.ReplaceAll(url.QueryEscape(name), "+", "%20")
	}
	return header
}
