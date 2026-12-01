package cluster

import (
	"context"
	"errors"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/downloader"
	"github.com/cloudreve/Cloudreve/v4/pkg/downloader/aria2"
	"github.com/cloudreve/Cloudreve/v4/pkg/downloader/qbittorrent"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/request"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
)

// Node is this server, as the place where tasks run.
type Node struct {
	model *ent.Node
}

// ID returns the ID of the node.
func (n *Node) ID() int {
	return n.model.ID
}

// Settings returns the settings of the node.
func (n *Node) Settings(ctx context.Context) *types.NodeSetting {
	return n.model.Settings
}

// CreateDownloader creates a downloader instance from the node for remote download tasks.
func (n *Node) CreateDownloader(ctx context.Context, c request.Client, settings setting.Provider) (downloader.Downloader, error) {
	return NewDownloader(ctx, c, settings, n.Settings(ctx))
}

// NewDownloader creates a new downloader instance from the node for remote download tasks.
func NewDownloader(ctx context.Context, c request.Client, settings setting.Provider, options *types.NodeSetting) (downloader.Downloader, error) {
	if options.Provider == types.DownloaderProviderQBittorrent {
		return qbittorrent.NewClient(logging.FromContext(ctx), c, settings, options.QBittorrentSetting)
	} else if options.Provider == types.DownloaderProviderAria2 {
		return aria2.New(logging.FromContext(ctx), settings, options.Aria2Setting), nil
	} else if options.Provider == "" {
		return nil, errors.New("downloader not configured for this node")
	} else {
		return nil, errors.New("unknown downloader provider")
	}
}
