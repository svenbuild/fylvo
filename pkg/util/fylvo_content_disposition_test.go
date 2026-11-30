package util

import (
	"mime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAttachmentHeader(t *testing.T) {
	require.Equal(t, `attachment; filename="a b.pdf"`, AttachmentHeader("a b.pdf"))
	require.Equal(t, `attachment; filename="_bersicht.pdf"; filename*=UTF-8''%C3%9Cbersicht.pdf`, AttachmentHeader("Übersicht.pdf"))
	for _, name := range []string{"Übersicht ä 2026.pdf", "a+ü b.txt", `"q" \ x.txt`, "50% ü; 'x'.zip", "a\r\nX: y"} {
		_, params, err := mime.ParseMediaType(AttachmentHeader(name))
		require.NoError(t, err, name)
		require.Equal(t, name, params["filename"], name)
	}
}
