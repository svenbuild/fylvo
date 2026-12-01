package inventory

import (
	"context"
	"fmt"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/node"
)

type (
	// NodeClient reads and changes the node of this server, the only one there is.
	NodeClient interface {
		TxOperator
		// GetMaster returns the node of this server.
		GetMaster(ctx context.Context) (*ent.Node, error)
		// UpdateMaster saves the settings and capabilities of the node of this server and activates it.
		UpdateMaster(ctx context.Context, n *ent.Node) (*ent.Node, error)
	}
)

func NewNodeClient(client *ent.Client) NodeClient {
	return &nodeClient{
		client: client,
	}
}

type nodeClient struct {
	client *ent.Client
}

func (c *nodeClient) SetClient(newClient *ent.Client) TxOperator {
	return &nodeClient{client: newClient}
}

func (c *nodeClient) GetClient() *ent.Client {
	return c.client
}

func (c *nodeClient) GetMaster(ctx context.Context) (*ent.Node, error) {
	return c.client.Node.Query().Where(node.TypeEQ(node.TypeMaster)).Order(node.ByID()).First(ctx)
}

func (c *nodeClient) UpdateMaster(ctx context.Context, n *ent.Node) (*ent.Node, error) {
	master, err := c.GetMaster(ctx)
	if err != nil {
		return nil, err
	}
	if n.ID != master.ID {
		return nil, fmt.Errorf("%d is not the node of this server", n.ID)
	}

	return c.client.Node.UpdateOne(master).
		SetStatus(node.StatusActive).
		SetSettings(n.Settings).
		SetCapabilities(n.Capabilities).
		Save(ctx)
}
