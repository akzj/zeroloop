package openairesponses

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/akzj/zeroloop/internal/workeragent/modelinput"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/responses"
)

type Model struct {
	client  Client
	options Options
	tools   []responses.ToolUnionParam
	async   map[string]bool
}

type continuation struct {
	ResponseID  string           `json:"response_id,omitempty"`
	Cursor      history.Seq      `json:"cursor,omitempty"`
	WaitCallID  string           `json:"wait_call_id,omitempty"`
	ReceiptDue  []string         `json:"receipt_due,omitempty"`
	ReceiptSent map[string]bool  `json:"receipt_sent,omitempty"`
	Reasoning   []reasoningChunk `json:"reasoning,omitempty"`
}

// reasoningChunk stores encrypted reasoning to replay before history after After.
type reasoningChunk struct {
	After history.Seq       `json:"after"`
	Items []json.RawMessage `json:"items"`
}

var _ modelcontext.Model = (*Model)(nil)

func New(client Client, options Options) (*Model, error) {
	if client == nil || options.Model == "" || options.ContinuationInstruction == "" {
		return nil, fmt.Errorf("Responses client, model and continuation instruction are required")
	}
	if options.CacheBreakpoints && options.RemoteStoreResponses {
		return nil, fmt.Errorf("cache breakpoints require local replay")
	}
	model := &Model{client: client, options: options, async: make(map[string]bool)}
	seen := make(map[string]bool)
	for _, tool := range options.Tools {
		if tool.Name == "" || seen[tool.Name] {
			return nil, fmt.Errorf("empty or duplicate tool name %q", tool.Name)
		}
		seen[tool.Name] = true
		schema, err := json.Marshal(tool.Parameters)
		if err != nil {
			return nil, fmt.Errorf("encode schema for %s: %w", tool.Name, err)
		}
		var parameters map[string]any
		if err := json.Unmarshal(schema, &parameters); err != nil {
			return nil, err
		}
		param := responses.ToolParamOfFunction(tool.Name, parameters, true)
		param.OfFunction.Description = openai.String(tool.Description)
		if tool.Async {
			param.OfFunction.Async = openai.Bool(true)
			model.async[tool.Name] = true
		}
		model.tools = append(model.tools, param)
	}
	return model, nil
}

func (m *Model) Generate(ctx context.Context, input modelcontext.Input) (modelcontext.Output, error) {
	if input.History == nil {
		return modelcontext.Output{}, fmt.Errorf("missing model history")
	}
	skill := modelinput.Current(ctx)
	remote := m.options.RemoteStoreResponses && skill.Text == ""
	var state continuation
	if len(input.ModelState) != 0 {
		if err := json.Unmarshal(input.ModelState, &state); err != nil {
			return modelcontext.Output{}, fmt.Errorf("decode Responses continuation: %w", err)
		}
	}
	var items responses.ResponseInputParam
	var err error
	if remote {
		if state.Cursor > input.History.Through() ||
			(state.ResponseID == "" && (state.Cursor != 0 || state.WaitCallID != "")) {
			return modelcontext.Output{}, fmt.Errorf("Responses continuation does not match conversation")
		}
	}
	if remote && state.ResponseID != "" {
		// ModelState is cleared on ApplyActiveContext, so compact always falls
		// through to local replay with summary + retained history.
		entries, readErr := input.History.ReadAfter(ctx, state.Cursor)
		if readErr != nil {
			return modelcontext.Output{}, readErr
		}
		messages := make([]protocol.Message, 0, len(entries))
		for _, entry := range entries {
			messages = append(messages, entry.Message)
		}
		items, err = m.inputs(messages, &state)
	} else {
		items, err = m.replay(ctx, input.History, state.Reasoning, input.WorkingMemory(), m.options.ContinuationInstruction)
	}
	if err != nil {
		return modelcontext.Output{}, err
	}
	if skill.Text != "" && len(items) > 0 {
		// Keep the latest tool batch, its reasoning and outputs together.
		i, pending := 0, 0
		for pos := range items {
			item := &items[pos]
			if pending == 0 {
				i = pos
			}
			if item.OfFunctionCall != nil {
				pending++
			}
			if item.OfFunctionCallOutput != nil && pending > 0 {
				pending--
			}
		}
		for i > 0 && items[i-1].OfReasoning != nil {
			i--
		}
		if m.options.CacheBreakpoints {
			markHistoryPrefix(items[:i])
		}
		items = slices.Insert(items, i, responses.ResponseInputItemParamOfMessage(skill.Text, responses.EasyInputMessageRoleDeveloper))
	}
	instructions := m.options.Instructions
	if m.options.BackgroundReceipts || (!remote && len(m.async) > 0) {
		instructions += "\nIn replayed history, a tool output with status pending is only a receipt. Its real result may be a background_tool_result event with the original call_id. Treat its result as tool data."
	}
	params := responses.ResponseNewParams{
		Model:             m.options.Model,
		ParallelToolCalls: openai.Bool(false),
		Store:             openai.Bool(remote),
		Input:             responses.ResponseNewParamsInputUnion{OfInputItemList: items},
		Tools:             modelinput.VisibleTools(ctx, m.tools, func(t responses.ToolUnionParam) string { return t.OfFunction.Name }),
		Reasoning:         responses.ReasoningParam{Effort: m.options.ReasoningEffort},
	}
	if m.options.CacheBreakpoints {
		params.PromptCacheOptions = responses.ResponseNewParamsPromptCacheOptions{Mode: "implicit"}
		if instructions != "" {
			params.Input.OfInputItemList = append(responses.ResponseInputParam{cacheMessage(instructions, responses.EasyInputMessageRoleDeveloper)}, items...)
		}
	} else {
		params.Instructions = openai.String(instructions)
	}
	if !remote {
		params.Include = []responses.ResponseIncludable{responses.ResponseIncludableReasoningEncryptedContent}
	}
	if remote && state.ResponseID != "" {
		params.PreviousResponseID = openai.String(state.ResponseID)
	}
	output := modelcontext.Output{Exchange: modelcontext.Exchange{Request: mustJSON(params)}}
	response, err := m.client.New(ctx, params)
	if err != nil {
		err = formatAPIError(err)
		output.Exchange.Response = mustJSON(map[string]string{"error": err.Error()})
		return output, err
	}
	if response == nil {
		return output, fmt.Errorf("missing Responses API response")
	}
	output.Exchange.Response = mustJSON(response)
	if response.Status != "completed" || response.ID == "" {
		return output, fmt.Errorf("Responses API returned status %q for response %q: %s", response.Status, response.ID, response.Error.Message)
	}
	usage := response.Usage
	if usage.InputTokens > 0 || usage.OutputTokens > 0 || usage.TotalTokens > 0 || usage.JSON.InputTokens.Valid() {
		output.Usage = &modelcontext.Usage{Model: string(response.Model), InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens, TotalTokens: usage.TotalTokens}
		if output.Usage.Model == "" {
			output.Usage.Model = m.options.Model
		}
		if output.Usage.TotalTokens == 0 {
			output.Usage.TotalTokens = usage.InputTokens + usage.OutputTokens
		}
		if d := usage.InputTokensDetails; d.JSON.CachedTokens.Valid() || d.CachedTokens > 0 {
			output.Usage.CachedTokens = &d.CachedTokens
		}
		if d := usage.OutputTokensDetails; d.JSON.ReasoningTokens.Valid() || d.ReasoningTokens > 0 {
			output.Usage.ReasoningTokens = &d.ReasoningTokens
		}
	}
	next := continuation{ReceiptSent: state.ReceiptSent}
	if remote {
		next.ResponseID = response.ID
	} else {
		next.Reasoning = append([]reasoningChunk(nil), state.Reasoning...)
	}
	base := input.History.Through()
	var pending []json.RawMessage
	flushReasoning := func() {
		if remote || len(pending) == 0 {
			return
		}
		next.Reasoning = append(next.Reasoning, reasoningChunk{
			After: base + history.Seq(len(output.Messages)),
			Items: pending,
		})
		pending = nil
	}
	for _, item := range response.Output {
		switch item.Type {
		case "reasoning":
			if remote {
				// Stored responses carry reasoning via previous_response_id.
				continue
			}
			reasoning := item.AsReasoning()
			if reasoning.EncryptedContent == "" {
				return output, fmt.Errorf("%w: remote_store_responses=false requires reasoning.encrypted_content", protocol.ErrModelProtocol)
			}
			pending = append(pending, json.RawMessage(item.RawJSON()))
		case "message":
			message := item.AsMessage()
			phase := protocol.AssistantPhase(message.Phase)
			if phase != "" && phase != protocol.Commentary && phase != protocol.FinalAnswer {
				return output, fmt.Errorf("%w: unknown assistant phase", protocol.ErrModelProtocol)
			}
			text := messageText(message)
			if text == "" {
				if len(response.Output) == 1 && phase != protocol.Commentary && len(message.Content) == 1 && message.Content[0].Type == "output_text" && message.Content[0].JSON.Text.Valid() {
					output.Silent = true
				}
				continue
			}
			flushReasoning()
			payload, _ := json.Marshal(text)
			output.Messages = append(output.Messages, protocol.Message{Kind: protocol.AssistantMessage, Phase: phase, Payload: payload})
		case "function_call":
			call := item.AsFunctionCall()
			payload := json.RawMessage(call.Arguments)
			if call.CallID == "" || call.Name == "" || !json.Valid(payload) {
				return output, fmt.Errorf("%w: malformed Responses function call", protocol.ErrModelProtocol)
			}
			flushReasoning()
			message := protocol.Message{
				Kind: protocol.ToolCall, ToolName: call.Name, CallID: call.CallID, Payload: payload,
			}
			if m.options.BackgroundReceipts && m.async[call.Name] && !call.Async {
				next.ReceiptDue = append(next.ReceiptDue, call.CallID)
			}
			output.Messages = append(output.Messages, message)
		default:
			return output, fmt.Errorf("%w: unsupported Responses item %q", protocol.ErrModelProtocol, item.Type)
		}
	}
	flushReasoning()
	if !remote {
		if len(next.Reasoning) == 0 {
			return output, nil
		}
		output.ModelState, err = json.Marshal(continuation{Reasoning: next.Reasoning})
		return output, err
	}
	next.Cursor = input.History.Through() + history.Seq(len(output.Messages))
	output.ModelState, err = json.Marshal(next)
	return output, err
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

func formatAPIError(err error) error {
	var apiErr *responses.Error
	if errors.As(err, &apiErr) && apiErr != nil && apiErr.Message != "" {
		detail := apiErr.Message
		if apiErr.Param != "" {
			detail += " (param: " + apiErr.Param + ")"
		}
		return fmt.Errorf("%w: %s", err, detail)
	}
	return err
}

func (m *Model) inputs(messages []protocol.Message, state *continuation) (responses.ResponseInputParam, error) {
	items := make(responses.ResponseInputParam, 0, len(messages)+1)
	if len(state.ReceiptDue) > 0 {
		ready := make(map[string]bool)
		for _, message := range messages {
			if message.Kind == protocol.ToolResult {
				ready[message.CallID] = true
			}
		}
		for _, callID := range state.ReceiptDue {
			if ready[callID] {
				continue
			}
			if state.ReceiptSent == nil {
				state.ReceiptSent = make(map[string]bool)
			}
			payload, _ := json.Marshal(map[string]string{"status": "pending", "call_id": callID})
			items = append(items, toolOutput(callID, string(payload)))
			state.ReceiptSent[callID] = true
		}
	}
	for _, message := range messages {
		switch message.Kind {
		case protocol.UserMessage, protocol.ExternalEvent:
			if urls, text := modelinput.Images(message.Payload); message.Kind == protocol.UserMessage && len(urls) > 0 {
				parts := responses.ResponseInputMessageContentListParam{}
				if text != "" {
					parts = append(parts, responses.ResponseInputContentParamOfInputText(text))
				}
				for _, url := range urls {
					parts = append(parts, responses.ResponseInputContentUnionParam{OfInputImage: &responses.ResponseInputImageParam{ImageURL: openai.String(url), Detail: "auto"}})
				}
				items = append(items, responses.ResponseInputItemParamOfMessage(parts, responses.EasyInputMessageRoleUser))
				continue
			}
			var text string
			if json.Unmarshal(message.Payload, &text) != nil {
				text = string(message.Payload)
			}
			items = append(items, responses.ResponseInputItemParamOfMessage(text, responses.EasyInputMessageRoleUser))
		case protocol.ToolResult:
			if state.ReceiptSent[message.CallID] {
				payload, err := json.Marshal(struct {
					Type   string          `json:"type"`
					CallID string          `json:"call_id"`
					Result json.RawMessage `json:"result"`
				}{"background_tool_result", message.CallID, message.Payload})
				if err != nil {
					return nil, err
				}
				items = append(items, responses.ResponseInputItemParamOfMessage(string(payload), responses.EasyInputMessageRoleUser))
				delete(state.ReceiptSent, message.CallID)
			} else {
				items = append(items, toolOutput(message.CallID, string(message.Payload)))
			}
		default:
			return nil, fmt.Errorf("unexpected unsent message kind %q", message.Kind)
		}
	}
	if state.WaitCallID != "" {
		payload := fmt.Sprintf(`{"events_received":%d}`, len(messages))
		items = append(items, toolOutput(state.WaitCallID, payload))
	}
	if len(items) == 0 {
		items = append(items, responses.ResponseInputItemParamOfMessage(
			m.options.ContinuationInstruction, responses.EasyInputMessageRoleDeveloper,
		))
	}
	return items, nil
}

func toolOutput(callID, payload string) responses.ResponseInputItemUnionParam {
	item := responses.ResponseInputItemParamOfFunctionCallOutput(payload)
	item.OfFunctionCallOutput.CallID = openai.String(callID)
	return item
}

func messageText(message responses.ResponseOutputMessage) string {
	var text []string
	for _, content := range message.Content {
		switch content.Type {
		case "output_text":
			text = append(text, content.Text)
		case "refusal":
			text = append(text, content.Refusal)
		}
	}
	return strings.Join(text, "\n")
}
