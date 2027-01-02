package openairesponses

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
	"github.com/openai/openai-go/v4/responses"
)

// IntentInput forks the active conversation without scheduling a normal turn,
// advancing the continuation or replacing the agent's reasoning state.
func (m *Model) IntentInput(ctx context.Context, in modelcontext.Input) (responses.ResponseInputParam, error) {
	var state continuation
	if len(in.ModelState) != 0 {
		if err := json.Unmarshal(in.ModelState, &state); err != nil {
			return nil, err
		}
	}
	return m.replay(ctx, in.History, state.Reasoning, in.WorkingMemory(), "")
}

// replay rebuilds locally retained conversation items and encrypted reasoning.
// Emit a receipt for an async call if the next recorded item isn't its result.
// The eventual result is then represented by an event, not a second tool output.
func (m *Model) replay(ctx context.Context, hist modelcontext.History, reasoning []reasoningChunk, summary, resume string) (responses.ResponseInputParam, error) {
	entries, err := hist.ReadAfter(ctx, 0)
	if err != nil {
		return nil, err
	}
	state := continuation{ReceiptSent: make(map[string]bool)}
	var items responses.ResponseInputParam
	if summary != "" {
		text := "Working memory from prior context:\n" + summary
		// The compaction fork has its own instructions and no continuation.
		if m.options.CacheBreakpoints && resume != "" {
			items = append(items, cacheMessage(text, responses.EasyInputMessageRoleUser))
		} else {
			items = append(items, responses.ResponseInputItemParamOfMessage(text, responses.EasyInputMessageRoleUser))
		}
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
		case protocol.AssistantMessage, protocol.ToolCall, protocol.LegacyWait:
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
				item := responses.ResponseInputItemParamOfMessage(text, responses.EasyInputMessageRoleAssistant)
				item.OfMessage.Phase = responses.EasyInputMessagePhase(message.Phase)
				items = append(items, item)
			case protocol.ToolCall, protocol.LegacyWait:
				items = append(items, responses.ResponseInputItemParamOfFunctionCall(string(message.Payload), message.CallID, message.ToolName))
				if message.Kind == protocol.LegacyWait {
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
	if resume != "" && (len(entries) == 0 || (latestOutput && !hadWait && entries[len(entries)-1].Kind == protocol.AssistantMessage)) {
		items = append(items, responses.ResponseInputItemParamOfMessage(resume, responses.EasyInputMessageRoleDeveloper))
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

// Stable instructions and working memory use the first two explicit slots.
func cacheMessage(text string, role responses.EasyInputMessageRole) responses.ResponseInputItemUnionParam {
	return responses.ResponseInputItemParamOfMessage(responses.ResponseInputMessageContentListParam{
		{OfInputText: &responses.ResponseInputTextParam{Text: text, PromptCacheBreakpoint: responses.ResponseInputTextPromptCacheBreakpointParam{Mode: "explicit"}}},
	}, role)
}

// markHistoryPrefix uses the remaining explicit slot before a moving skill.
// Keep earlier text in the same block representation as the boundary moves:
// changing a previous breakpoint from a content array back to a string would
// make the serialized prefix unstable. Only request-local replay items change.
func markHistoryPrefix(prefix responses.ResponseInputParam) {
	for i := range prefix {
		item := &prefix[i]
		if m := item.OfMessage; m != nil && m.Content.OfString.Valid() {
			parts := responses.ResponseInputMessageContentListParam{responses.ResponseInputContentParamOfInputText(m.Content.OfString.Value)}
			// The SDK's easy-message union only exposes input_text with a
			// breakpoint. Responses requires output_text for assistant history.
			if m.Role == responses.EasyInputMessageRoleAssistant {
				parts[0].OfInputText.SetExtraFields(map[string]any{"type": "output_text"})
			}
			m.Content = responses.EasyInputMessageContentUnionParam{OfInputItemContentList: parts}
		}
		if out := item.OfFunctionCallOutput; out != nil && out.Output.OfString.Valid() {
			parts := responses.ResponseFunctionCallOutputItemListParam{responses.ResponseFunctionCallOutputItemParamOfInputText(out.Output.OfString.Value)}
			out.Output = responses.ResponseInputItemFunctionCallOutputOutputUnionParam{OfResponseFunctionCallOutputItemArray: parts}
		}
	}

	// Never add a synthetic message or mark private reasoning / call arguments.
	for i := len(prefix) - 1; i >= 0; i-- {
		item := &prefix[i]
		if m := item.OfMessage; m != nil {
			parts := m.Content.OfInputItemContentList
			if len(parts) == 0 {
				continue
			}
			last := parts[len(parts)-1]
			if last.OfInputText != nil {
				last.OfInputText.PromptCacheBreakpoint = responses.ResponseInputTextPromptCacheBreakpointParam{Mode: "explicit"}
				return
			}
			if last.OfInputImage != nil {
				last.OfInputImage.PromptCacheBreakpoint = responses.ResponseInputImagePromptCacheBreakpointParam{Mode: "explicit"}
				return
			}
		}
		if out := item.OfFunctionCallOutput; out != nil {
			parts := out.Output.OfResponseFunctionCallOutputItemArray
			if n := len(parts); n > 0 && parts[n-1].OfInputText != nil {
				parts[n-1].OfInputText.PromptCacheBreakpoint = responses.ResponseInputTextContentPromptCacheBreakpointParam{Mode: "explicit"}
				return
			}
		}
	}
}
