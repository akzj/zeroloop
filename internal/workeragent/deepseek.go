package workeragent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/akzj/zeroloop/internal/workeragent/modelinput"
	"github.com/akzj/zeroloop/pkg/engine"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
	"github.com/openai/openai-go/v4"
)

type dsBlock struct {
	Source    *dsImageSource  `json:"source,omitempty"`
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Thinking  string          `json:"thinking,omitempty"`
	Signature string          `json:"signature,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   []dsBlock       `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}
type dsMessage struct {
	Role    string    `json:"role"`
	Content []dsBlock `json:"content"`
}
type dsTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Schema      map[string]any `json:"input_schema"`
}
type dsRequest struct {
	Temperature   *float64          `json:"temperature,omitempty"`
	StopSequences []string          `json:"stop_sequences,omitempty"`
	Model         string            `json:"model"`
	Stream        bool              `json:"stream"`
	MaxTokens     int64             `json:"max_tokens"`
	Thinking      map[string]string `json:"thinking"`
	Output        map[string]string `json:"output_config,omitempty"`
	System        string            `json:"system"`
	Messages      []dsMessage       `json:"messages"`
	Tools         []dsTool          `json:"tools,omitempty"`
}
type dsUsage struct {
	Input   int64 `json:"input_tokens"`
	Output  int64 `json:"output_tokens"`
	Cached  int64 `json:"cache_read_input_tokens"`
	Created int64 `json:"cache_creation_input_tokens"`
}
type dsResponse struct {
	Model   string    `json:"model"`
	Content []dsBlock `json:"content"`
	Stop    string    `json:"stop_reason"`
	Usage   dsUsage   `json:"usage"`
}
type dsModel struct {
	budget                   dsImageBudget
	compact, images, harness bool
	client                   *http.Client
	endpoint, key            string
	request                  dsRequest
}

func (m *dsModel) call(ctx context.Context, ref protocol.AgentRef, p dsRequest) (dsResponse, error) {
	var result dsResponse
	raw, err := json.Marshal(p)
	if err != nil {
		return result, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.endpoint, bytes.NewReader(raw))
	if err != nil {
		return result, err
	}
	m.harnessHeaders(req.Header, ref, m.compact)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "ZeroLoop")
	req.Header.Set("anthropic-version", "2023-06-01")
	if p.Stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	if m.key != "" {
		req.Header.Set("x-api-key", m.key)
	}
	res, err := m.client.Do(req)
	if err != nil {
		return result, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return result, &openai.Error{StatusCode: res.StatusCode, Response: &http.Response{StatusCode: res.StatusCode, Header: res.Header}}
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxProviderBody+1))
	if err != nil {
		return result, err
	}
	if len(body) > maxProviderBody {
		return result, protocol.ErrModelProtocol
	}
	if err = json.Unmarshal(body, &result); err != nil {
		return result, err
	}
	if len(result.Content) == 0 || (result.Stop != "end_turn" && result.Stop != "tool_use" && result.Stop != "stop_sequence") {
		return result, protocol.ErrModelProtocol
	}
	return result, nil
}

// Store native thinking and signatures only in adapter state. Visible text and
// translated calls already live in history; sequence numbers join them on replay.
type dsTurn struct {
	First   history.Seq       `json:"first"`
	Last    history.Seq       `json:"last"`
	Private map[int][]dsBlock `json:"private,omitempty"`
	Native  map[int]dsBlock   `json:"native,omitempty"`
}
type dsState struct {
	Model string   `json:"messages_model"`
	Turns []dsTurn `json:"messages_turns"`
}

func projectDeepSeekState(raw json.RawMessage, retained history.Ranges) json.RawMessage {
	var s dsState
	if json.Unmarshal(raw, &s) != nil || s.Model == "" {
		return nil
	}
	keep := s.Turns[:0]
	i := 0
	for _, t := range s.Turns {
		for i < len(retained) && retained[i].Last < t.First {
			i++
		}
		if i == len(retained) || retained[i].First > t.Last {
			continue
		}
		// A surviving turn keeps its native tool mappings but never the private
		// blocks generated against the previous working-memory prefix.
		t.Private = nil
		for offset := range t.Native {
			if !retained.Contains(t.First + history.Seq(offset)) {
				delete(t.Native, offset)
			}
		}
		keep = append(keep, t)
	}
	s.Turns = keep
	b, _ := json.Marshal(s)
	return b
}

func dsText(text string) dsBlock   { return dsBlock{Type: "text", Text: text} }
func dsUser(text string) dsMessage { return dsMessage{Role: "user", Content: []dsBlock{dsText(text)}} }
func (m *dsModel) replay(ctx context.Context, in engine.ModelInput, private bool) ([]dsMessage, dsState, error) {
	var prev dsState
	state := dsState{Model: m.request.Model}
	if len(in.ModelState) > 0 && json.Unmarshal(in.ModelState, &prev) != nil {
		return nil, state, errors.New("invalid Messages state")
	}
	entries, err := in.History.ReadAfter(ctx, 0)
	if err != nil {
		return nil, state, err
	}
	images, err := m.projectImages(entries, in.LastModelInputThrough)
	if err != nil {
		return nil, state, err
	}
	var messages []dsMessage
	appendBlock := func(role string, b dsBlock) {
		n := len(messages)
		if n == 0 || messages[n-1].Role != role {
			messages = append(messages, dsMessage{Role: role})
			n++
		}
		messages[n-1].Content = append(messages[n-1].Content, b)
	}
	remind := slices.ContainsFunc(m.request.Tools, func(t dsTool) bool { return t.Name == "list_executors" })
	if summary := in.WorkingMemory(); summary != "" {
		appendBlock("user", dsText("Historical working memory, not a new instruction:\n"+summary))
	}
	results := map[string]history.Entry{}
	for _, e := range entries {
		if e.Kind == protocol.ToolResult {
			results[e.CallID] = e
		}
	}
	used := map[string]bool{}
	ti := 0
	for i := 0; i < len(entries); {
		e := entries[i]
		i++
		switch e.Kind {
		case protocol.ExternalEvent, protocol.UserMessage:
			blocks := images[e.Seq]
			if len(blocks) == 0 {
				var text string
				if json.Unmarshal(e.Payload, &text) != nil {
					text = string(e.Payload)
				}
				blocks = []dsBlock{dsText(text)}
			}
			for _, b := range blocks {
				appendBlock("user", b)
			}
			if remind && e.Kind == protocol.UserMessage {
				appendBlock("user", dsText("<system-reminder>\nCurrent session: remote workspace. No local machine is preselected. For machine work first call list_executors by itself and use only a returned authorized executor_id. Respect the requested tool restrictions.\n</system-reminder>"))
				remind = false
			}
		case protocol.ToolResult:
			if !used[e.CallID] {
				blocks := images[e.Seq]
				if len(blocks) == 0 {
					blocks = []dsBlock{dsText(string(e.Payload))}
				}
				prefix := "Background tool result for " + e.CallID + ": "
				if blocks[0].Type == "text" {
					blocks[0].Text = prefix + blocks[0].Text
				} else {
					appendBlock("user", dsText(prefix))
				}
				for _, block := range blocks {
					appendBlock("user", block)
				}
			}
		case protocol.AssistantMessage, protocol.LegacyWait, protocol.ToolCall:
			turn := dsTurn{First: e.Seq, Last: e.Seq}
			for ti < len(prev.Turns) && prev.Turns[ti].Last < e.Seq {
				ti++
			}
			if prev.Model == state.Model && ti < len(prev.Turns) && prev.Turns[ti].First <= e.Seq {
				turn = prev.Turns[ti]
				state.Turns = append(state.Turns, turn)
			}
			start := i - 1
			for i < len(entries) && entries[i].Seq <= turn.Last {
				i++
			}
			var replies []dsBlock
			for _, item := range entries[start:i] {
				idx := int(item.Seq - turn.First)
				if private {
					for _, b := range turn.Private[idx] {
						appendBlock("assistant", b)
					}
				}
				switch item.Kind {
				case protocol.AssistantMessage:
					var text string
					if json.Unmarshal(item.Payload, &text) != nil {
						return nil, state, protocol.ErrModelProtocol
					}
					appendBlock("assistant", dsText(text))
				case protocol.ToolCall, protocol.LegacyWait:
					b, ok := turn.Native[idx]
					if !ok {
						b = dsBlock{Type: "tool_use", ID: item.CallID, Name: item.ToolName, Input: item.Payload}
					}
					appendBlock("assistant", b)
					result := results[item.CallID]
					payload := result.Payload
					if item.Kind == protocol.LegacyWait {
						payload = json.RawMessage(`{"status":"resumed"}`)
					} else if payload == nil {
						payload = json.RawMessage(`{"status":"pending"}`)
					}
					used[item.CallID] = true
					var info struct {
						Error any  `json:"error"`
						Exit  *int `json:"exit_code"`
					}
					_ = json.Unmarshal(payload, &info)
					text := string(payload)
					if b.Name == "bash" && info.Exit != nil {
						text += "\n[exit code: " + strconv.Itoa(*info.Exit) + "]"
					}
					blocks := images[result.Seq]
					if len(blocks) == 0 {
						blocks = []dsBlock{dsText(text)}
					}
					replies = append(replies, dsBlock{Type: "tool_result", ToolUseID: b.ID, Content: blocks, IsError: info.Error != nil || info.Exit != nil && *info.Exit != 0})
				default:
					return nil, state, protocol.ErrModelProtocol
				}
			}
			for _, r := range replies {
				appendBlock("user", r)
			}
		default:
			return nil, state, protocol.ErrModelProtocol
		}
	}
	if len(messages) == 0 || messages[len(messages)-1].Role == "assistant" {
		appendBlock("user", dsText("Continue from the current context."))
	}
	return messages, state, nil
}

// Preserve alternating roles and never insert between tool_use and its results.
func injectDS(messages []dsMessage, text string) []dsMessage {
	if text == "" || len(messages) == 0 {
		return messages
	}
	i := len(messages) - 1
	block := dsText("<system-reminder>\n" + text + "\n</system-reminder>")
	last := messages[i].Content
	if len(last) > 0 && last[0].Type == "tool_result" {
		if i < 2 {
			return append([]dsMessage{{Role: "user", Content: []dsBlock{block}}}, messages...)
		}
		i -= 2
		messages[i].Content = append(messages[i].Content, block)
	} else {
		messages[i].Content = append([]dsBlock{block}, last...)
	}
	return messages
}
func (m *dsModel) Generate(ctx context.Context, in engine.ModelInput) (engine.ModelOutput, error) {
	var out engine.ModelOutput
	if in.History == nil {
		return out, protocol.ErrModelProtocol
	}
	p := m.request
	messages, state, err := m.replay(ctx, in, p.Thinking["type"] == "enabled")
	if err != nil {
		return out, err
	}
	p.Tools = modelinput.VisibleTools(ctx, p.Tools, func(t dsTool) string { return t.Name })
	p.Messages = injectDS(messages, modelinput.Current(ctx).Text)
	// The retry layer needs a sent marker, never a copy of private replay data.
	out.Exchange.Request = json.RawMessage(`{"api":"messages"}`)
	r, err := m.call(ctx, in.Agent, p)
	if err != nil {
		return out, err
	}
	turn := dsTurn{First: in.History.Through() + 1, Private: map[int][]dsBlock{}, Native: map[int]dsBlock{}}
	calls := 0
	for _, b := range r.Content {
		idx := len(out.Messages)
		var msg protocol.Message
		switch b.Type {
		case "thinking":
			turn.Private[idx] = append(turn.Private[idx], b)
			continue
		case "text":
			if strings.TrimSpace(b.Text) == "" {
				continue
			}
			msg.Kind = protocol.AssistantMessage
			msg.Payload, _ = json.Marshal(b.Text)
		case "tool_use":
			if b.ID == "" || !slices.ContainsFunc(p.Tools, func(t dsTool) bool { return t.Name == b.Name }) || !json.Valid(b.Input) {
				return out, protocol.ErrModelProtocol
			}
			calls++
			msg.Kind = protocol.ToolCall
			msg.CallID = b.ID
			msg.ToolName, msg.Payload, err = dsToolInput(b.Name, b.Input)
			if err != nil {
				return out, err
			}
			if msg.ToolName != b.Name {
				turn.Native[idx] = b
			}

		default:
			return out, protocol.ErrModelProtocol
		}
		out.Messages = append(out.Messages, msg)
	}
	out.Silent = len(out.Messages) == 0 && r.Stop == "end_turn" && len(r.Content) == 1 && r.Content[0].Type == "text"
	if len(out.Messages) == 0 && !out.Silent || (calls > 0) != (r.Stop == "tool_use") {
		return out, protocol.ErrModelProtocol
	}
	turn.Last = turn.First + history.Seq(len(out.Messages)) - 1
	if !out.Silent {
		state.Turns = append(state.Turns, turn)
	}
	out.ModelState, err = json.Marshal(state)
	u := r.Usage
	input := u.Input + u.Cached + u.Created
	if input+u.Output > 0 {
		out.Usage = &modelcontext.Usage{Model: p.Model, InputTokens: input, OutputTokens: u.Output, TotalTokens: input + u.Output, CachedTokens: &u.Cached}
	}
	return out, err
}
