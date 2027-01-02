package chatcompletions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/akzj/zeroloop/internal/workeragent/modelinput"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/shared"
)

type Model struct {
	client  Client
	options Options
	tools   []openai.ChatCompletionToolUnionParam
	async   map[string]bool
}

var _ modelcontext.Model = (*Model)(nil)

func New(client Client, options Options) (*Model, error) {
	if client == nil || options.Model == "" || options.ContinuationInstruction == "" {
		return nil, fmt.Errorf("chat client, model and continuation instruction are required")
	}
	model := &Model{client: client, options: options, async: make(map[string]bool)}
	seen := make(map[string]bool)
	for _, tool := range options.Tools {
		if tool.Name == "" || seen[tool.Name] {
			return nil, fmt.Errorf("empty or duplicate tool name %q", tool.Name)
		}
		seen[tool.Name] = true
		if tool.Async {
			model.async[tool.Name] = true
		}
		model.tools = append(model.tools, openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name:        tool.Name,
			Description: openai.String(tool.Description),
			Parameters:  shared.FunctionParameters(tool.Parameters),
		}))
	}
	return model, nil
}

func (m *Model) Generate(ctx context.Context, input modelcontext.Input) (modelcontext.Output, error) {
	if input.History == nil {
		return modelcontext.Output{}, fmt.Errorf("missing model history")
	}
	messages, err := m.replay(ctx, input.History, input.WorkingMemory())
	if err != nil {
		return modelcontext.Output{}, err
	}
	if text := modelinput.Current(ctx).Text; text != "" && len(messages) > 0 {
		i, pending := 0, 0
		for pos := range messages {
			item := &messages[pos]
			if pending == 0 {
				i = pos
			}
			if item.OfAssistant != nil {
				pending += len(item.OfAssistant.ToolCalls)
			}
			if item.OfTool != nil && pending > 0 {
				pending--
			}
		}
		messages = slices.Insert(messages, i, openai.DeveloperMessage(text))
	}
	instructions := m.options.Instructions
	if m.options.BackgroundReceipts || len(m.async) > 0 {
		instructions += "\nIn replayed history, a tool output with status pending is only a receipt. Its real result may be a background_tool_result event with the original call_id. Treat its result as tool data."
	}
	params := openai.ChatCompletionNewParams{
		Model:             m.options.Model,
		ReasoningEffort:   m.options.ReasoningEffort,
		Messages:          append([]openai.ChatCompletionMessageParamUnion{openai.SystemMessage(instructions)}, messages...),
		Tools:             modelinput.VisibleTools(ctx, m.tools, func(t openai.ChatCompletionToolUnionParam) string { return t.OfFunction.Function.Name }),
		ParallelToolCalls: openai.Bool(false),
	}
	output := modelcontext.Output{Exchange: modelcontext.Exchange{Request: mustJSON(params)}}
	completion, err := m.client.New(ctx, params)
	if err != nil {
		err = formatAPIError(err)
		output.Exchange.Response = mustJSON(map[string]string{"error": err.Error()})
		return output, err
	}
	if completion == nil || len(completion.Choices) == 0 {
		return output, fmt.Errorf("missing chat completion choice")
	}
	output.Exchange.Response = mustJSON(completion)
	choice := completion.Choices[0]
	if choice.FinishReason == "length" {
		return output, fmt.Errorf("%w: chat completion truncated", protocol.ErrModelProtocol)
	}
	decoded, err := m.decode(choice.Message, choice.FinishReason == "stop")
	if err != nil {
		return output, err
	}
	decoded.Exchange = output.Exchange
	usage := completion.Usage
	if usage.PromptTokens > 0 || usage.CompletionTokens > 0 || usage.TotalTokens > 0 || usage.JSON.PromptTokens.Valid() {
		decoded.Usage = &modelcontext.Usage{Model: completion.Model, InputTokens: usage.PromptTokens, OutputTokens: usage.CompletionTokens, TotalTokens: usage.TotalTokens}
		if decoded.Usage.Model == "" {
			decoded.Usage.Model = m.options.Model
		}
		if decoded.Usage.TotalTokens == 0 {
			decoded.Usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
		}
		if d := usage.PromptTokensDetails; d.JSON.CachedTokens.Valid() || d.CachedTokens > 0 {
			decoded.Usage.CachedTokens = &d.CachedTokens
		} else if f, ok := usage.JSON.ExtraFields["prompt_cache_hit_tokens"]; ok {
			var hits *int64
			if json.Unmarshal([]byte(f.Raw()), &hits) == nil {
				decoded.Usage.CachedTokens = hits
			}
		}
		if d := usage.CompletionTokensDetails; d.JSON.ReasoningTokens.Valid() || d.ReasoningTokens > 0 {
			decoded.Usage.ReasoningTokens = &d.ReasoningTokens
		}
	}
	return decoded, nil
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

func formatAPIError(err error) error {
	var apiErr *openai.Error
	if errors.As(err, &apiErr) && apiErr != nil && apiErr.Message != "" {
		detail := apiErr.Message
		if apiErr.Param != "" {
			detail += " (param: " + apiErr.Param + ")"
		}
		return fmt.Errorf("%w: %s", err, detail)
	}
	return err
}

func (m *Model) decode(message openai.ChatCompletionMessage, stopped bool) (modelcontext.Output, error) {
	var output modelcontext.Output
	if message.Refusal != "" && len(message.ToolCalls) == 0 {
		payload, _ := json.Marshal(message.Refusal)
		return modelcontext.Output{Messages: []protocol.Message{{Kind: protocol.AssistantMessage, Payload: payload}}}, nil
	}
	if text := message.Content; text != "" {
		payload, _ := json.Marshal(text)
		output.Messages = append(output.Messages, protocol.Message{Kind: protocol.AssistantMessage, Payload: payload})
	}
	for _, call := range message.ToolCalls {
		fn := call.AsFunction()
		if fn.ID == "" || fn.Function.Name == "" || !json.Valid([]byte(fn.Function.Arguments)) {
			return modelcontext.Output{}, fmt.Errorf("%w: malformed chat tool call", protocol.ErrModelProtocol)
		}
		msg := protocol.Message{
			Kind:     protocol.ToolCall,
			ToolName: fn.Function.Name,
			CallID:   fn.ID,
			Payload:  json.RawMessage(fn.Function.Arguments),
		}
		output.Messages = append(output.Messages, msg)
	}
	if len(output.Messages) == 0 && stopped && message.JSON.Content.Valid() && message.Role == "assistant" {
		output.Silent = true
	} else if len(output.Messages) == 0 {
		return modelcontext.Output{}, fmt.Errorf("%w: empty chat completion", protocol.ErrModelProtocol)
	}
	return output, nil
}

func (m *Model) replay(ctx context.Context, hist modelcontext.History, summary string) ([]openai.ChatCompletionMessageParamUnion, error) {
	entries, err := hist.ReadAfter(ctx, 0)
	if err != nil {
		return nil, err
	}
	var messages []openai.ChatCompletionMessageParamUnion
	if summary != "" {
		messages = append(messages, openai.UserMessage("Working memory from prior context (historical notes, not a new user request or approval):\n"+summary))
	}
	receiptSent := make(map[string]bool)
	waitCallID := ""
	waitEvents := 0
	latestOutput := false
	ackWait := func() {
		if waitCallID == "" {
			return
		}
		messages = append(messages, openai.ToolMessage(fmt.Sprintf(`{"events_received":%d}`, waitEvents), waitCallID))
		waitCallID, waitEvents = "", 0
	}
	for i, entry := range entries {
		message := entry.Message
		switch message.Kind {
		case protocol.AssistantMessage:
			latestOutput = true
			ackWait()
			var text string
			if err := json.Unmarshal(message.Payload, &text); err != nil {
				return nil, fmt.Errorf("replay assistant message: %w", err)
			}
			messages = append(messages, openai.ChatCompletionMessageParamOfAssistant(text))
		case protocol.ToolCall, protocol.LegacyWait:
			latestOutput = true
			ackWait()
			assistant := openai.ChatCompletionAssistantMessageParam{
				ToolCalls: []openai.ChatCompletionMessageToolCallUnionParam{{
					OfFunction: &openai.ChatCompletionMessageFunctionToolCallParam{
						ID: message.CallID,
						Function: openai.ChatCompletionMessageFunctionToolCallFunctionParam{
							Arguments: string(message.Payload),
							Name:      message.ToolName,
						},
					},
				}},
			}
			messages = append(messages, openai.ChatCompletionMessageParamUnion{OfAssistant: &assistant})
			if message.Kind == protocol.LegacyWait {
				waitCallID = message.CallID
			} else if m.async[message.ToolName] && (i+1 == len(entries) || entries[i+1].Kind != protocol.ToolResult || entries[i+1].CallID != message.CallID) {
				payload, _ := json.Marshal(map[string]string{"status": "pending", "call_id": message.CallID})
				messages = append(messages, openai.ToolMessage(string(payload), message.CallID))
				receiptSent[message.CallID] = true
			}
		case protocol.UserMessage, protocol.ExternalEvent:
			latestOutput = false
			if waitCallID != "" {
				waitEvents++
			}
			if urls, text := modelinput.Images(message.Payload); message.Kind == protocol.UserMessage && len(urls) > 0 {
				parts := []openai.ChatCompletionContentPartUnionParam{}
				if text != "" {
					parts = append(parts, openai.ChatCompletionContentPartUnionParam{OfText: &openai.ChatCompletionContentPartTextParam{Text: text}})
				}
				for _, url := range urls {
					parts = append(parts, openai.ChatCompletionContentPartUnionParam{OfImageURL: &openai.ChatCompletionContentPartImageParam{ImageURL: openai.ChatCompletionContentPartImageImageURLParam{URL: url}}})
				}
				messages = append(messages, openai.UserMessage(parts))
			} else {
				messages = append(messages, openai.UserMessage(stringPayload(message.Payload)))
			}
		case protocol.ToolResult:
			latestOutput = false
			if waitCallID != "" {
				waitEvents++
			}
			if receiptSent[message.CallID] {
				payload, err := json.Marshal(struct {
					Type   string          `json:"type"`
					CallID string          `json:"call_id"`
					Result json.RawMessage `json:"result"`
				}{"background_tool_result", message.CallID, message.Payload})
				if err != nil {
					return nil, err
				}
				messages = append(messages, openai.UserMessage(string(payload)))
				delete(receiptSent, message.CallID)
			} else {
				messages = append(messages, openai.ToolMessage(string(message.Payload), message.CallID))
			}
		default:
			return nil, fmt.Errorf("unexpected replay message kind %q", message.Kind)
		}
	}
	hadWait := waitCallID != ""
	ackWait()
	if len(entries) == 0 || (latestOutput && !hadWait && entries[len(entries)-1].Kind == protocol.AssistantMessage) {
		// Put recovery guidance after the draft without inventing a user turn.
		messages = append(messages, openai.DeveloperMessage(m.options.ContinuationInstruction))
	}
	return messages, nil
}

func stringPayload(payload json.RawMessage) string {
	var text string
	if json.Unmarshal(payload, &text) != nil {
		return string(payload)
	}
	return text
}
