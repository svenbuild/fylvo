package request

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Fylvo: the addresses in a torrent file come from whoever made it, and the downloader asks them. They get
// the same check as those in a magnet link.

const (
	// maxTorrentDepth is how deep lists and dictionaries in a torrent file may lie in each other.
	maxTorrentDepth = 32
	// maxTorrentAddresses is how many addresses a torrent file may list, the same ones counted again.
	maxTorrentAddresses = 5000
	// maxTorrentAddress is how long one of them may be. It can end up in the error of the task.
	maxTorrentAddress = 8192
	// maxTorrentHosts is how many different hosts a torrent file may name. Each one is looked up.
	maxTorrentHosts = 500
	// maxTorrentLookups is how long all these lookups may take together.
	maxTorrentLookups = time.Minute
)

// ErrNoTorrent is returned for data that is not a torrent file.
var ErrNoTorrent = errors.New("not a torrent file")

var (
	// torrentNumber also allows 1.23E+9, which some programs write as the date.
	torrentNumber = regexp.MustCompile(`^[+-]?[0-9][0-9.E+-]*$`)
	// publicName is a name with a dot whose end is no number. A name without a dot can be a device in the
	// network of the downloader, and some programs read 2130706433 or 0x7f.1 as an IPv4 address.
	publicName = regexp.MustCompile(`^([a-zA-Z0-9_-]+\.)+[a-zA-Z][a-zA-Z0-9-]*\.?$`)
)

// ValidateTorrent returns an error wrapping ErrUnsafeURL if a tracker, web seed or node named in the torrent
// file data is an address that ValidateExternalURL would refuse. A public name that does not exist is no
// reason to refuse it: many torrents still name trackers that are gone.
func ValidateTorrent(ctx context.Context, data []byte, opt SSRFOptions) error {
	if opt.Disabled {
		return nil
	}

	addresses, err := torrentAddresses(data)
	if err != nil {
		return err
	}
	hosts := map[string]struct{}{}
	for key, values := range addresses {
		for _, raw := range values {
			host := raw
			// Each node is a list of a host and a port, all others are URLs.
			if key != "nodes" {
				u, err := url.Parse(strings.TrimSpace(raw))
				if err != nil || hidesHost(u) {
					return fmt.Errorf("torrent %s=%q: %w", key, raw, ErrUnsafeURL)
				}
				if host = u.Hostname(); host == "" {
					// aria2 adds the name of the torrent to a web seed, "http://" could become any host.
					if raw != "" && (key == "url-list" || key == "httpseeds") {
						return fmt.Errorf("torrent %s=%q has no host: %w", key, raw, ErrUnsafeURL)
					}
					continue
				}
			}
			hosts[host] = struct{}{}
		}
	}
	if len(hosts) > maxTorrentHosts {
		return fmt.Errorf("torrent names %d hosts: %w", len(hosts), ErrUnsafeURL)
	}

	ctx, cancel := context.WithTimeout(ctx, maxTorrentLookups)
	defer cancel()
	for host := range hosts {
		err := validateHost(ctx, host, opt)
		if err != nil && !(errors.Is(err, errNoSuchName) && publicName.MatchString(host)) {
			return fmt.Errorf("torrent host %q: %w", host, err)
		}
	}
	return ctx.Err()
}

// torrentAddresses returns the strings under each key of a torrent file that names addresses.
func torrentAddresses(data []byte) (map[string][]string, error) {
	r := bencodeReader{data: data}
	if !r.next('d') {
		return nil, ErrNoTorrent
	}
	addresses := map[string][]string{}
	hasInfo := false
	for !r.next('e') {
		key, err := r.string()
		if err != nil {
			return nil, err
		}
		switch name := string(key); name {
		case "announce", "announce-list", "url-list", "httpseeds", "nodes":
			// With a key twice, the downloader could take the other one.
			if _, twice := addresses[name]; twice {
				return nil, ErrNoTorrent
			}
			found := []string{}
			if err := r.value(1, &found); err != nil {
				return nil, err
			}
			addresses[name] = found
			continue
		case "info":
			if hasInfo || len(r.data) == 0 || r.data[0] != 'd' {
				return nil, ErrNoTorrent
			}
			hasInfo = true
		}
		if err := r.value(1, nil); err != nil {
			return nil, err
		}
	}
	if !hasInfo {
		return nil, ErrNoTorrent
	}
	return addresses, nil
}

// bencodeReader reads the format of torrent files: numbers, strings, lists and dictionaries.
type bencodeReader struct {
	data []byte
}

// value reads one value. The strings in it are added to found, unless that is nil.
func (r *bencodeReader) value(depth int, found *[]string) error {
	if depth > maxTorrentDepth {
		return ErrNoTorrent
	}
	switch {
	case r.next('i'):
		number, rest, ok := bytes.Cut(r.data, []byte("e"))
		// A downloader may read an odd number differently, and with it all that follows.
		if !ok || !torrentNumber.Match(number) {
			return ErrNoTorrent
		}
		r.data = rest
		return nil
	case r.next('l'):
		for !r.next('e') {
			if err := r.value(depth+1, found); err != nil {
				return err
			}
		}
		return nil
	case r.next('d'):
		for !r.next('e') {
			if _, err := r.string(); err != nil {
				return err
			}
			if err := r.value(depth+1, found); err != nil {
				return err
			}
		}
		return nil
	}

	text, err := r.string()
	if err != nil || found == nil {
		return err
	}
	if len(*found) == maxTorrentAddresses || len(text) > maxTorrentAddress {
		return fmt.Errorf("torrent lists too many or too long addresses: %w", ErrUnsafeURL)
	}
	*found = append(*found, string(text))
	return nil
}

// next reports whether char comes next, and reads it.
func (r *bencodeReader) next(char byte) bool {
	if len(r.data) > 0 && r.data[0] == char {
		r.data = r.data[1:]
		return true
	}
	return false
}

func (r *bencodeReader) string() ([]byte, error) {
	digits, _, ok := bytes.Cut(r.data[:min(len(r.data), 20)], []byte(":"))
	if !ok {
		return nil, ErrNoTorrent
	}
	length, err := strconv.ParseUint(string(digits), 10, 32)
	rest := r.data[len(digits)+1:]
	if err != nil || length > uint64(len(rest)) {
		return nil, ErrNoTorrent
	}
	r.data = rest[length:]
	return rest[:length], nil
}
