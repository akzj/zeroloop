package storeprotocol

import (
	"context"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
)

type EnrollNodeRequest struct {
	Node          centeridentity.Node
	Name          string
	TLSHash       [32]byte
	WorkerSignKey []byte
	Actor         string
}

type RevokeNodeRequest struct {
	Node  centeridentity.Node
	Actor string
}

type NodeEvent struct {
	Node  centeridentity.Node
	State centeridentity.NodeRouteState
	Actor string
	At    time.Time
}

type NodeAuthority interface {
	EnrollNode(context.Context, EnrollNodeRequest) error
	RevokeNode(context.Context, RevokeNodeRequest) error
	AuthoritativeBinding(context.Context, centeridentity.Node) (centeridentity.Binding, error)
}
