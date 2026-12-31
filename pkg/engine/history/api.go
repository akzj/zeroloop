// Package history defines ordered, committed conversation history independently of runtime state.
package history

import (
	"context"

	"github.com/akzj/zeroloop/protocol"
)

// Seq starts at one and never changes. Zero denotes an empty history.
type Seq uint64

type Entry struct {
	// SourceAgent identifies the original scope of encrypted input inherited by a branch.
	SourceAgent protocol.AgentID `json:"source_agent,omitempty"`
	Seq         Seq              `json:"seq"`
	protocol.Message
}

// Reader returns caller-owned entries in (after, through], in ascending order.
type Reader interface {
	ReadHistory(ctx context.Context, agent protocol.AgentRef, after, through Seq) ([]Entry, error)
}
