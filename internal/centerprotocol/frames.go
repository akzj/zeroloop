package centerprotocol

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/akzj/zeroloop/pkg/transport"
)

// Each direction allocates its own correlation IDs. Events have none.
// Only the payload decoder knows the business data for a method.
type WorkerFrame struct {
	Kind    string          `json:"kind"`
	Method  string          `json:"method"`
	ID      uint64          `json:"id,omitempty"`
	Payload json.RawMessage `json:"payload"`
}

const (
	InboxMethod   = "inbox"
	ContextMethod = "context"
	StateMethod   = "agent.state"
	PreviewMethod = "reply.preview"
)

func WorkerMessage(kind, method string, id uint64, payload any) (WorkerFrame, error) {
	raw, err := json.Marshal(payload)
	return WorkerFrame{kind, method, id, raw}, err
}

func SendWorker(ctx context.Context, conn transport.Channel, kind, method string, id uint64, payload any) error {
	f, err := WorkerMessage(kind, method, id, payload)
	if err != nil {
		return err
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return conn.Send(ctx, b)
}

func ParseWorker(b []byte) (WorkerFrame, error) {
	var f WorkerFrame
	if json.Unmarshal(b, &f) != nil || len(f.Payload) == 0 || string(f.Payload) == "null" || f.Method == "" || (f.Kind == "event") != (f.ID == 0) {
		return WorkerFrame{}, errors.New("invalid worker frame")
	}
	return f, nil
}
