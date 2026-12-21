package workeragent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/chatcompletions"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/modelcontext"
	"github.com/akzj/zeroloop/openairesponses"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/responses"
)

const (
	waitTool        = "wait"
	replyPrompt     = "Answer the latest user message with a nonempty plain-text reply, in the user's language. Call wait only after providing that reply. Never use wait as the entire answer."
	prompt          = replyPrompt + " You cannot run commands, access tools or send messages elsewhere."
	promptWithTasks = replyPrompt + " You may call run_registered_task with executor_id and task (registry name only). Do not invent argv or scripts."
	continuePrompt  = "If you have already given a complete plain-text reply for this turn, call wait. Otherwise provide the reply before calling wait."
	maxProviderBody = 1 << 20
)

type Config struct {
	Provider, BaseURL, Model, APIKeyEnv, CAFile string
	ReasoningEffort                             string
	AutoCompactLimit                            int64
	Timeout                                     time.Duration
	StateDir                                    string     // optional durable jsonstore path root; empty = memory
	Jobs                                        *JobClient // optional Center job submitter for run_registered_task
	ToolHTTP                                    *http.Client
	ToolBaseURL                                 string
}

func directModel(c Config) (zeroloop.Model, zeroloop.UpdateContext, func(), error) {
	u, err := servicehttp.HTTPS(c.BaseURL)
	if err != nil || u.RawPath != "" || strings.TrimSpace(c.Model) == "" || len(c.Model) > 256 || c.Timeout <= 0 || c.Timeout > 4*time.Minute {
		return nil, nil, nil, errors.New("an explicit HTTPS model base URL, model name and timeout up to 4m are required")
	}
	if c.Provider != "chat" && c.Provider != "responses" {
		return nil, nil, nil, errors.New("provider must be chat or responses")
	}
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	var apiKey string
	if c.APIKeyEnv != "" {
		apiKey = os.Getenv(c.APIKeyEnv)
		if strings.TrimSpace(apiKey) == "" || strings.ContainsAny(apiKey, "\n\r") {
			return nil, nil, nil, errors.New("configured model API credential is missing or invalid")
		}
	}
	client, err := servicehttp.Client(c.Timeout, c.CAFile)
	if err != nil {
		return nil, nil, nil, errors.New("could not configure model TLS trust")
	}
	client.Transport = boundedTransport{client.Transport}
	// Construct individual services: the top-level SDK client would load
	// ambient OPENAI_* endpoint, credential and header configuration.
	opts := []option.RequestOption{option.WithBaseURL(u.String()), option.WithHTTPClient(client), option.WithMaxRetries(0)}
	if apiKey != "" {
		opts = append(opts, option.WithAPIKey(apiKey))
	}
	waitSchema := map[string]any{
		"type": "object", "properties": map[string]any{},
		"required": []string{}, "additionalProperties": false,
	}
	taskSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"executor_id": map[string]any{"type": "string"},
			"task":        map[string]any{"type": "string"},
		},
		"required":             []string{"executor_id", "task"},
		"additionalProperties": false,
	}
	instructions := prompt
	chatTools := []chatcompletions.Tool{{Name: waitTool, Description: "Finish the turn.", Parameters: waitSchema}}
	respTools := []openairesponses.Tool{{Name: waitTool, Description: "Finish the turn.", Parameters: waitSchema}}
	if c.Jobs != nil {
		instructions = promptWithTasks
		chatTools = append(chatTools, chatcompletions.Tool{
			Name: taskTool, Description: "Run an operator-registered Executor task by name.", Parameters: taskSchema,
		})
		respTools = append(respTools, openairesponses.Tool{
			Name: taskTool, Description: "Run an operator-registered Executor task by name.", Parameters: taskSchema,
		})
	}
	if c.ToolHTTP != nil {
		instructions += " Use send_to for explicit delivery to the user or to a peer Agent. If you already sent the answer to id=user, you may call wait without repeating it. Use list_executors to discover available operations before starting an Executor job."
	}
	for _, tool := range agentToolDefinitions(c) {
		chatTools = append(chatTools, chatcompletions.Tool{Name: tool.name, Description: tool.description, Parameters: tool.schema})
		respTools = append(respTools, openairesponses.Tool{Name: tool.name, Description: tool.description, Parameters: tool.schema})
	}
	var model zeroloop.Model
	var update zeroloop.UpdateContext
	if c.Provider == "chat" {
		svc := openai.NewChatCompletionService(opts...)
		model, err = chatcompletions.New(&svc, chatcompletions.Options{Model: c.Model, Instructions: instructions, ContinuationInstruction: continuePrompt, WaitToolName: waitTool, Tools: chatTools})
	} else {
		svc := responses.NewResponseService(opts...)
		effort := responses.ReasoningEffort(c.ReasoningEffort)
		model, err = openairesponses.New(&svc, openairesponses.Options{Model: c.Model, ReasoningEffort: effort, Instructions: instructions, ContinuationInstruction: continuePrompt, WaitToolName: waitTool, Tools: respTools})
		if c.AutoCompactLimit > 0 {
			update = autoCompact(c, &svc)
		}
	}
	if err != nil {
		client.CloseIdleConnections()
		return nil, nil, nil, err
	}
	return model, update, client.CloseIdleConnections, nil
}

type boundedTransport struct{ http.RoundTripper }

func (t boundedTransport) CloseIdleConnections() {
	if closer, ok := t.RoundTripper.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func (t boundedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.RoundTripper.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxProviderBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxProviderBody {
		return nil, errors.New("model response too large")
	}
	res.Body = io.NopCloser(bytes.NewReader(body))
	return res, nil
}

// One active turn at a time. Bound the number of model calls
// and keep provider traces and unexpected tool payloads out of the checkpoint.
type guardedModel struct {
	zeroloop.Model
	calls   atomic.Int32
	hasText atomic.Bool
	budget  int32
	allowed map[string]bool
}

func (m *guardedModel) Generate(ctx context.Context, in zeroloop.ModelInput) (zeroloop.ModelOutput, error) {
	for m.calls.Add(1) <= m.budget {
		out, err := m.generate(ctx, in)
		if err != nil {
			return zeroloop.ModelOutput{}, err
		}
		if len(out.Messages) == 1 && out.Messages[0].Kind == zeroloop.Wait && !m.hasText.Load() {
			// Retry the same committed input without recording an empty turn.
			if err := ctx.Err(); err != nil {
				return zeroloop.ModelOutput{}, err
			}
			continue
		}
		for _, msg := range out.Messages {
			var text string
			if msg.Kind == zeroloop.AssistantMessage && json.Unmarshal(msg.Payload, &text) == nil && strings.TrimSpace(text) != "" {
				m.hasText.Store(true)
			}
		}
		return out, nil
	}
	return zeroloop.ModelOutput{}, errors.New("model did not finish within the turn budget")
}

func (m *guardedModel) generate(ctx context.Context, in zeroloop.ModelInput) (zeroloop.ModelOutput, error) {
	out, err := m.Model.Generate(ctx, in)
	if err != nil {
		return zeroloop.ModelOutput{}, errors.New("model request failed")
	}
	out.Exchange = modelcontext.Exchange{}
	n := 0
	for _, msg := range out.Messages {
		n += len(msg.Payload) + len(msg.ToolName) + len(msg.CallID)
		switch msg.Kind {
		case zeroloop.AssistantMessage:
		case zeroloop.Wait:
			if msg.ToolName != waitTool || len(msg.Payload) > 32 {
				return zeroloop.ModelOutput{}, errors.New("model requested an unsupported action")
			}
		case zeroloop.ToolCall:
			if !m.allowed[msg.ToolName] || len(msg.Payload) > 24<<10 {
				return zeroloop.ModelOutput{}, errors.New("model requested an unsupported action")
			}
		default:
			return zeroloop.ModelOutput{}, errors.New("model requested an unsupported action")
		}
	}
	// ModelState may contain encrypted reasoning replayed across many turns.
	if len(out.Messages) > 32 || n > 32<<10 || len(out.ModelState) > 8<<20 {
		return zeroloop.ModelOutput{}, errors.New("model turn output too large")
	}
	return out, nil
}
