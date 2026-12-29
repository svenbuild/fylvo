package ssrftest

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"runtime"
	"strings"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/pkg/request"
	"github.com/stretchr/testify/assert"
)

func TestValidateTorrent(t *testing.T) {
	ctx := context.Background()
	const info = "4:infod6:lengthi5e4:name5:a.txte"
	check := func(torrent string, opt request.SSRFOptions) error {
		return request.ValidateTorrent(ctx, []byte(torrent), opt)
	}

	for _, torrent := range []string{
		"d8:announce26:http://127.0.0.1:6800/anno" + info + "e",
		"d13:announce-listll19:udp://8.8.8.8:80/an" + "el18:http://10.0.0.5/anee" + info + "e",
		"d" + info + "8:url-list18:http://192.168.1.1e",
		"d" + info + "8:url-listl18:http://192.168.1.1ee",
		"d9:httpseedsl22:http://169.254.169.254e" + info + "e",
		"d" + info + "5:nodesll9:127.0.0.1i6881eeee",
		"d8:announce17:http://localhost." + info + "e",
		"d8:announce17:http://2130706433" + info + "e",
		"d8:announce12:http://0x7f." + info + "e",
		"d8:announce16:http://0x7f.0x1/" + info + "e",
		"d8:announce17:http://redis:6379" + info + "e",
		"d" + info + "5:nodesll17:10.0.0.5\x00.exampleei6881eeee",
		"d4:infod6:lengthi5e4:name9:127.0.0.1e8:url-list7:http://e",
		"d4:infod5:filesld6:lengthi5e4:pathl1:aeee4:name9:127.0.0.1e8:url-listl7:http://ee",
		"d13:announce-listl" + strings.Repeat("18:udp://8.8.8.8:80/a", 5001) + "e" + info + "e",
	} {
		assert.ErrorIs(t, check(torrent, request.SSRFOptions{}), request.ErrUnsafeURL, torrent)
		assert.NoError(t, check(torrent, request.SSRFOptions{Disabled: true}), torrent)
	}

	local := "d8:announce20:http://10.0.0.5:80/a" + info + "e"
	assert.ErrorIs(t, check(local, request.SSRFOptions{}), request.ErrUnsafeURL)
	assert.NoError(t, check(local, request.SSRFOptions{AllowedCIDRs: []string{"10.0.0.0/8"}}))

	// A tracker that is gone is no reason to refuse the torrent.
	assert.NoError(t, check("d8:announce23:http://tracker.invalid/"+"13:announce-listll19:udp://8.8.8.8:80/anee"+info+"e", request.SSRFOptions{}))
	assert.NoError(t, check("d"+info+"e", request.SSRFOptions{}))
	assert.NoError(t, check("d8:announce0:13:creation datei+1.23E+9e"+info+"8:url-list0:e", request.SSRFOptions{}))

	// aria2 asks 127.0.0.1 and 10.0.0.5 here.
	for _, address := range []string{"http://8.8.8.8:?@127.0.0.1:6800/x", "udp://8.8.8.8:#@10.0.0.5:53/", "http://?@127.0.0.1/"} {
		torrent := fmt.Sprintf("d8:announce%d:%s%se", len(address), address, info)
		assert.ErrorIs(t, check(torrent, request.SSRFOptions{}), request.ErrUnsafeURL, torrent)
		magnet := "magnet:?xt=urn:btih:abc&tr=" + url.QueryEscape(address)
		assert.ErrorIs(t, request.ValidateExternalURL(ctx, magnet, request.SSRFOptions{}), request.ErrUnsafeURL, magnet)
	}
	assert.ErrorIs(t, request.ValidateExternalURL(ctx, "http://8.8.8.8:?@127.0.0.1:6800/x", request.SSRFOptions{}), request.ErrUnsafeURL)
	assert.NoError(t, request.ValidateExternalURL(ctx, "http://8.8.8.8/x?mail=a@example.com", request.SSRFOptions{}))
	assert.NoError(t, request.ValidateExternalURL(ctx, "magnet:?xt=urn:btih:abc&dn=a@b&tr=udp://8.8.8.8:80/a", request.SSRFOptions{}))

	// The text of the error is stored with the task.
	for _, char := range []string{"\x01", "a"} {
		err := check(fmt.Sprintf("d8:announce%d:http://%s%se", 7+(1<<20), strings.Repeat(char, 1<<20), info), request.SSRFOptions{})
		assert.ErrorIs(t, err, request.ErrUnsafeURL)
		assert.Less(t, len(err.Error()), 1000)
	}

	for _, broken := range []string{"", "e", "i5e", "<metalink/>", "d", "d8:announce", "d8:announce99:xe", "d8:announce-1:xe",
		"d8:announce1:a8:announce1:b" + info + "e", "d" + info + info + "e", "di5e1:ae", "d8:announce18:udp://8.8.8.8:80/ae",
		"d4:info1:ae", "d4:infod1:a" + strings.Repeat("l", 1<<20),
		// aria2 reads the number as 5 and then a tracker, so the rest must not be seen as one long text.
		"d1:alieli5ee8:announce19:http://127.0.0.1:804:infod6:lengthi5e4:name1:a12:piece lengthi16384e6:pieces20:xxxxxxxxxxxxxxxxxxxxeee",
	} {
		assert.Error(t, check(broken, request.SSRFOptions{}), broken[:min(len(broken), 40)])
	}
}

// lookups is a name server that answers every question with the code rcode.
func lookups(rcode byte) *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			// Two bytes with the length come before the message. A question becomes an answer with few bits.
			for buf := make([]byte, 4096); ; {
				n, err := server.Read(buf)
				if err != nil {
					return
				}
				buf[4] |= 0x80
				buf[5] = buf[5]&0xf0 | rcode
				_, _ = server.Write(buf[:n])
			}
		}()
		return client, nil
	}}
}

// Only a name that does not exist is let through, not one whose lookup failed.
func TestValidateTorrentUnknownNames(t *testing.T) {
	torrent := []byte("d8:announce27:http://tracker.example.com/4:infod4:name1:aee")
	const serverFailure, noSuchName = 2, 3
	check := func(rcode byte) error {
		return request.ValidateTorrent(context.Background(), torrent, request.SSRFOptions{Resolver: lookups(rcode)})
	}
	assert.NoError(t, check(noSuchName))
	assert.ErrorIs(t, check(serverFailure), request.ErrUnsafeURL)
}

// The values nobody asks for take no memory, however many there are.
func TestValidateTorrentMemory(t *testing.T) {
	torrent := []byte("d4:infod4:name1:ae1:xl" + strings.Repeat("le", 16<<20-100) + "ee")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	assert.NoError(t, request.ValidateTorrent(context.Background(), torrent, request.SSRFOptions{}))
	runtime.ReadMemStats(&after)
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(1<<20))
}
