package admin

import (
	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/pkg/cluster"
	"github.com/cloudreve/Cloudreve/v4/pkg/request"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/gin-gonic/gin"
)

// GetNode returns the node of this server, which holds the settings of its downloader.
func GetNode(c *gin.Context) (*ent.Node, error) {
	node, err := dependency.FromContext(c).NodeClient().GetMaster(c)
	if err != nil {
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to get node", err)
	}

	return node, nil
}

type (
	NodeService struct {
		Node *ent.Node `json:"node" binding:"required"`
	}
	NodeParamCtx struct{}
)

// TestDownloader tests the connection to the downloader.
func (service *NodeService) TestDownloader(c *gin.Context) (string, error) {
	dep := dependency.FromContext(c)
	if service.Node.Settings == nil {
		return "", serializer.NewError(serializer.CodeParamErr, "Settings are required", nil)
	}

	dl, err := cluster.NewDownloader(c, dep.RequestClient(request.WithContext(c)), dep.SettingProvider(), service.Node.Settings)
	if err != nil {
		return "", serializer.NewError(serializer.CodeParamErr, "Failed to create downloader", err)
	}

	version, err := dl.Test(c)
	if err != nil {
		return "", serializer.NewError(serializer.CodeParamErr, "Failed to test downloader: "+err.Error(), nil)
	}

	return version, nil
}

// Update saves the settings and capabilities of the node.
func (service *NodeService) Update(c *gin.Context) (*ent.Node, error) {
	dep := dependency.FromContext(c)
	if service.Node.Settings == nil || service.Node.Capabilities == nil {
		return nil, serializer.NewError(serializer.CodeParamErr, "Settings and capabilities are required", nil)
	}

	node, err := dep.NodeClient().UpdateMaster(c, service.Node)
	if err != nil {
		return nil, serializer.NewError(serializer.CodeDBError, "Failed to update node", err)
	}

	// reload node pool
	np, err := dep.NodePool(c)
	if err != nil {
		return nil, serializer.NewError(serializer.CodeInternalSetting, "Failed to get node pool", err)
	}
	np.Upsert(c, node)

	return node, nil
}
