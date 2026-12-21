package workeragent

import (
	"bytes"
	"context"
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
	prompt          = "Answer the user's message in plain assistant text. After finishing the answer, call wait. You cannot run commands, access tools or send messages elsewhere."
	promptWithTasks = "Answer the user's message in plain assistant text. You may call run_registered_task with executor_id and task (registry name only). After finishing, call wait. Do not invent argv or scripts."
	continuePrompt  = "If the current answer is complete, call wait. Otherwise finish the answer in plain text and then call wait."
	maxProviderBody = 1 << 20
)

type Config struct {
	Provider, BaseURL, Model, APIKeyEnv, CAFile string
	Timeout                                     time.Duration
	StateDir                                    string     // optional durable jsonstore path root; empty = memory
	Jobs                                        *JobClient // optional Center job submitter for run_registered_task
}

func directModel(c Config) (zeroloop.Model, func(), error) {
	u, err := servicehttp.HTTPS(c.BaseURL)
	if err != nil || u.RawPath != "" || strings.TrimSpace(c.Model) == "" || len(c.Model) > 256 || c.Timeout <= 0 || c.Timeout > 4*time.Minute {
		return nil, nil, errors.New("an explicit HTTPS model base URL, model name and timeout up to 4m are required")
	}
	if c.Provider != "chat" && c.Provider != "responses" {
		return nil, nil, errors.New("provider must be chat or responses")
	}
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	var apiKey string
	if c.APIKeyEnv != "" {
		apiKey = os.Getenv(c.APIKeyEnv)
		if strings.TrimSpace(apiKey) == "" || strings.ContainsAny(apiKey, "\n\r") {
			return nil, nil, errors.New("configured model API credential is missing or invalid")
		}
	}
	client, err := servicehttp.Client(c.Timeout, c.CAFile)
	if err != nil {
		return nil, nil, errors.New("could not configure model TLS trust")
	}
	client.Transport = boundedTransport{client.Transport}
	// Construct individual services: the top-level SDK client would load
	// ambient OPENAI_* endpoint, credential and header configuration.
	opts := []option.RequestOption{option.WithBaseURL(u.String()), option.WithHTTPClient(client), option.WithMaxRetries(0)}
	if apiKey != "" {
		opts = append(opts, option.WithAPIKey(apiKey))
	}
	waitSchema := map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}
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
	var model zeroloop.Model
	if c.Provider == "chat" {
		svc := openai.NewChatCompletionService(opts...)
		model, err = chatcompletions.New(&svc, chatcompletions.Options{Model: c.Model, Instructions: instructions, ContinuationInstruction: continuePrompt, WaitToolName: waitTool, Tools: chatTools})
	} else {
		svc := responses.NewResponseService(opts...)
		model, err = openairesponses.New(&svc, openairesponses.Options{Model: c.Model, Instructions: instructions, ContinuationInstruction: continuePrompt, WaitToolName: waitTool, Tools: respTools})
	}
	return model, client.CloseIdleConnections, err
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
	calls atomic.Int32
}

func (m *guardedModel) Generate(ctx context.Context, in zeroloop.ModelInput) (zeroloop.ModelOutput, error) {
	if m.calls.Add(1) > 4 {
		return zeroloop.ModelOutput{}, errors.New("model did not finish within the turn budget")
	}
	out, err := m.Model.Generate(ctx, in)
	if err != nil {
		return zeroloop.ModelOutput{}, errors.New("model request failed")
	}
	out.Exchange = modelcontext.Exchange{}
	n := len(out.ModelState)
	for _, msg := range out.Messages {
		n += len(msg.Payload) + len(msg.ToolName) + len(msg.CallID)
		switch msg.Kind {
		case zeroloop.AssistantMessage:
		case zeroloop.Wait:
			if msg.ToolName != waitTool || len(msg.Payload) > 32 {
				return zeroloop.ModelOutput{}, errors.New("model requested an unsupported action")
			}
		case zeroloop.ToolCall:
			if msg.ToolName != taskTool || len(msg.Payload) > 512 {
				return zeroloop.ModelOutput{}, errors.New("model requested an unsupported action")
			}
		default:
			return zeroloop.ModelOutput{}, errors.New("model requested an unsupported action")
		}
	}
	if len(out.Messages) > 32 || n > 16<<10 {
		return zeroloop.ModelOutput{}, errors.New("model turn output too large")
	}
	return out, nil
}
