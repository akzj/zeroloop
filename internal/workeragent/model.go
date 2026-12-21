package workeragent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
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
	prompt          = "Process available messages and events. Call wait when there is no work left."
	promptWithTasks = prompt + " You may call run_registered_task with executor_id and task (registry name only)."
	continuePrompt  = "Continue processing the inbox and tool results. Call wait when idle."
	maxProviderBody = 1 << 20
)

type Config struct {
	Provider, BaseURL, Model, APIKeyEnv, CAFile string
	ReasoningEffort                             string
	AutoCompactLimit                            int64
	Timeout                                     time.Duration
	StateDir                                    string
	MaxActive                                   int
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
	chatTools := []chatcompletions.Tool{{Name: waitTool, Description: "Yield execution until new input arrives.", Parameters: waitSchema}}
	respTools := []openairesponses.Tool{{Name: waitTool, Description: "Yield execution until new input arrives.", Parameters: waitSchema}}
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
		instructions += " Use send_to to publish user-visible messages (id=user) or to message a peer Agent. You can send zero or more messages for any input. Use list_executors before starting an Executor job."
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

// guardedModel validates provider output without sharing state between Agent runs.
type guardedModel struct {
	zeroloop.Model
	allowed map[string]bool
}

func (m *guardedModel) Generate(ctx context.Context, in zeroloop.ModelInput) (zeroloop.ModelOutput, error) {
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
