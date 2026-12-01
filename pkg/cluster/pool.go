package cluster

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/node"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
)

// NodePool holds the node of this server.
type NodePool interface {
	// Upsert replaces the node after its settings changed.
	Upsert(ctx context.Context, node *ent.Node)
	// Get returns the node, if it has the given capability.
	Get(ctx context.Context, capability types.NodeCapability) (*Node, error)
}

var ErrNoAvailableNode = fmt.Errorf("no available node found")

type nodePool struct {
	node atomic.Pointer[ent.Node]
}

func NewNodePool(ctx context.Context, client inventory.NodeClient) (NodePool, error) {
	master, err := client.GetMaster(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, fmt.Errorf("failed to get the node of this server: %w", err)
	}

	pool := &nodePool{}
	pool.node.Store(master)
	return pool, nil
}

func (p *nodePool) Upsert(ctx context.Context, n *ent.Node) {
	p.node.Store(n)
}

func (p *nodePool) Get(ctx context.Context, capability types.NodeCapability) (*Node, error) {
	n := p.node.Load()
	if n == nil || n.Status != node.StatusActive || n.Capabilities == nil || !n.Capabilities.Enabled(int(capability)) {
		return nil, fmt.Errorf("no node found with capability %d: %w", capability, ErrNoAvailableNode)
	}

	return &Node{model: n}, nil
}
