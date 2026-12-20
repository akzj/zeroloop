package openairesponses

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/akzj/zeroloop/history"
	"github.com/akzj/zeroloop/modelcontext"
	"github.com/akzj/zeroloop/protocol"
	"github.com/openai/openai-go/v4/responses"
)

// replay rebuilds locally retained conversation items and encrypted reasoning.
// Emit a receipt for an async call if the next recorded item isn't its result.
// The eventual result is then represented by an event, not a second tool output.
func (m *Model) replay(ctx context.Context, hist modelcontext.History, reasoning []reasoningChunk, summary string, from history.Seq) (responses.ResponseInputParam, error) {
	entries, err := modelcontext.ReadActive(ctx, hist, from)
	if err != nil {
		return nil, err
	}
	state := continuation{ReceiptSent: make(map[string]bool)}
	var items responses.ResponseInputParam
	if summary != "" {
		items = append(items, responses.ResponseInputItemParamOfMessage(
			"Working memory from prior context:\n"+summary, responses.EasyInputMessageRoleUser))
	}
	waitEvents := 0
	latestOutput := false
	appendReasoning := func(after history.Seq) error {
		for _, chunk := range reasoning {
			if chunk.After != after {
				continue
			}
			for _, raw := range chunk.Items {
				item, err := reasoningInput(raw)
				if err != nil {
					return err
				}
				items = append(items, item)
			}
		}
		return nil
	}
	ackWait := func() {
		if state.WaitCallID == "" {
			return
		}
		items = append(items, toolOutput(state.WaitCallID, fmt.Sprintf(`{"events_received":%d}`, waitEvents)))
		state.WaitCallID, waitEvents = "", 0
	}
	for i, entry := range entries {
		message := entry.Message
		switch message.Kind {
		case protocol.AssistantMessage, protocol.ToolCall, protocol.Wait:
			latestOutput = true
			ackWait()
			// Chunks are keyed by the committed history prefix before this item.
			if err := appendReasoning(entry.Seq - 1); err != nil {
				return nil, err
			}
			switch message.Kind {
			case protocol.AssistantMessage:
				var text string
				if err := json.Unmarshal(message.Payload, &text); err != nil {
					return nil, fmt.Errorf("replay assistant message: %w", err)
				}
				items = append(items, responses.ResponseInputItemParamOfMessage(text, responses.EasyInputMessageRoleAssistant))
			case protocol.ToolCall, protocol.Wait:
				items = append(items, responses.ResponseInputItemParamOfFunctionCall(string(message.Payload), message.CallID, message.ToolName))
				if message.Kind == protocol.Wait {
					state.WaitCallID = message.CallID
				} else if m.async[message.ToolName] && (i+1 == len(entries) || entries[i+1].Kind != protocol.ToolResult || entries[i+1].CallID != message.CallID) {
					payload, _ := json.Marshal(map[string]string{"status": "pending", "call_id": message.CallID})
					items = append(items, toolOutput(message.CallID, string(payload)))
					state.ReceiptSent[message.CallID] = true
				}
			}
		case protocol.UserMessage, protocol.ExternalEvent, protocol.ToolResult:
			latestOutput = false
			if state.WaitCallID != "" {
				waitEvents++
			}
			delta, err := m.inputs([]protocol.Message{message}, &continuation{ReceiptSent: state.ReceiptSent})
			if err != nil {
				return nil, err
			}
			items = append(items, delta...)
		default:
			return nil, fmt.Errorf("unexpected replay message kind %q", message.Kind)
		}
	}
	if err := appendReasoning(hist.Through()); err != nil {
		return nil, err
	}
	hadWait := state.WaitCallID != ""
	ackWait()
	if len(entries) == 0 || (latestOutput && !hadWait && entries[len(entries)-1].Kind == protocol.AssistantMessage) {
		items = append(items, responses.ResponseInputItemParamOfMessage(m.options.ContinuationInstruction, responses.EasyInputMessageRoleDeveloper))
	}
	return items, nil
}

func reasoningInput(raw json.RawMessage) (responses.ResponseInputItemUnionParam, error) {
	var reasoning responses.ResponseReasoningItemParam
	if err := json.Unmarshal(raw, &reasoning); err != nil {
		return responses.ResponseInputItemUnionParam{}, fmt.Errorf("decode reasoning item: %w", err)
	}
	return responses.ResponseInputItemUnionParam{OfReasoning: &reasoning}, nil
}
