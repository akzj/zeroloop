// Package mailbox defines durable inbound events and their ordering contract.
package mailbox

import (
	"context"

	"github.com/akzj/zeroloop/protocol"
)

// Mailbox atomically appends or deduplicates an event, returning its sequence.
// ReadAfter returns caller-owned events in sequence order without consuming them.
type Mailbox interface {
	Append(context.Context, protocol.AgentRef, protocol.Event) (protocol.EventSeq, error)
	ReadAfter(context.Context, protocol.AgentRef, protocol.EventSeq) ([]protocol.QueuedEvent, error)
}

// PendingCounter is an optional Mailbox fast path. It counts the same events
// ReadAfter would return without loading their payloads.
type PendingCounter interface {
	PendingCount(context.Context, protocol.AgentRef, protocol.EventSeq) (int, error)
}
