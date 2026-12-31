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
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/llmcatalog"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/internal/workeragent/chatcompletions"
	"github.com/akzj/zeroloop/internal/workeragent/jsonstore"
	"github.com/akzj/zeroloop/internal/workeragent/openairesponses"
	"github.com/akzj/zeroloop/internal/workeragent/prompts"
	"github.com/akzj/zeroloop/pkg/engine"
	"github.com/akzj/zeroloop/protocol"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/responses"
)

const (
	maxProviderBody = 1 << 20
	// A decoded script byte can occupy six bytes as an escaped JSON argument.
	maxShellArguments = 6*centerprotocol.MaxShellBytes + 12*centerprotocol.MaxExecIntentChars + 1024
)

type Config struct {
	branchOverhead                              int
	DeepSeek                                    *storeprotocol.DeepSeekOptions
	Catalog                                     llmcatalog.Catalog
	RouteProfiles                               bool
	bound, checkEndpoint                        bool
	ModelNetwork                                ModelNetworkPolicy `json:"-"`
	Profile                                     string
	Previews                                    *PreviewChannel
	IntentEnabled                               bool
	PromptCacheBreakpoints                      bool
	MeterUsage                                  bool
	meter                                       *usageMeter
	CompactTimeout                              time.Duration
	DevCompactDumps                             bool `json:"-"`
	ReplyKeys                                   replyKeyIssuer
	Images                                      *ImageReader
	Provider, BaseURL, Model, APIKeyEnv, CAFile string
	ReasoningEffort                             string
	ContextWindow                               int64
	AutoCompactLimit                            int64
	Timeout                                     time.Duration // Total HTTP request budget (Worker JSON).
	IdleTimeout                                 time.Duration // Codex provider inactivity budget.
	StateDir                                    string
	WorkspaceKeys                               jsonstore.WorkspaceKeys
	MigrateWorkspaceState                       bool
	MaxActive                                   int
	Jobs                                        *JobClient // optional Center Shell job submitter
	ListExecutors                               func(context.Context, storeprotocol.ChatOrigin) ([]storeprotocol.AvailableExecutor, error)
	ToolHTTP                                    *http.Client
	ToolBaseURL                                 string
	OnStateChange                               func(protocol.AgentStateChange)
}

func directModel(c Config) (engine.Model, engine.UpdateContext, func(), error) {
	env := prompts.Environment{
		DeepSeek:      c.Profile == DeepSeekProfile,
		Model:         c.Model,
		Intent:        c.IntentEnabled,
		Communication: c.ToolHTTP != nil,
		Jobs:          c.Jobs != nil,
		Images:        c.Images != nil && (c.Profile != DeepSeekProfile || c.dsImages()),
	}
	return providerModel(c, env.Instructions(""))
}

func providerModel(c Config, instructions string) (engine.Model, engine.UpdateContext, func(), error) {
	if err := c.ValidateProfile(); err != nil {
		return nil, nil, nil, err
	}
	u, err := servicehttp.HTTPS(c.BaseURL)
	if err != nil || u.RawPath != "" || strings.TrimSpace(c.Model) == "" || len(c.Model) > 256 {
		return nil, nil, nil, errors.New("an explicit HTTPS model base URL and model name are required")
	}
	if d := c.DeepSeek; d != nil && d.StreamIdleTimeoutMS > 0 {
		c.IdleTimeout = time.Duration(d.StreamIdleTimeoutMS) * time.Millisecond
	}
	if c.Timeout < 0 || c.Timeout > 4*time.Minute || c.IdleTimeout < 0 || (c.Timeout == 0 && c.IdleTimeout == 0) {
		return nil, nil, nil, errors.New("invalid model request or idle timeout")
	}
	if c.PromptCacheBreakpoints && c.Provider != "responses" {
		return nil, nil, nil, errors.New("prompt cache breakpoints require Responses")
	}
	if c.Provider != "chat" && c.Provider != "responses" && c.Profile != DeepSeekProfile {
		return nil, nil, nil, errors.New("provider must be chat, responses or messages with the deepseek profile")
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
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if c.checkEndpoint {
		client.Transport.(*http.Transport).DialContext = c.ModelNetwork.dialer(c.BaseURL).DialContext
	}
	if c.bound {
		client.Transport = boundTransport{client.Transport, c.Model, c.Provider, strings.TrimRight(c.BaseURL, "/")}
	}
	transport := boundedTransport{RoundTripper: client.Transport, meter: c.meter}
	inference := transport
	inference.idleTimeout = c.IdleTimeout
	inference.previews = c.Previews
	inference.dsStream = c.Profile == DeepSeekProfile
	client.Transport = inference
	// Construct individual services: the top-level SDK client would load
	// ambient OPENAI_* endpoint, credential and header configuration.
	opts := []option.RequestOption{option.WithBaseURL(u.String()), option.WithHTTPClient(client), option.WithMaxRetries(0)}
	if apiKey != "" {
		opts = append(opts, option.WithAPIKey(apiKey))
	}
	var chatTools []chatcompletions.Tool
	var respTools []openairesponses.Tool
	for _, tool := range agentToolDefinitions(c) {
		chatTools = append(chatTools, chatcompletions.Tool{Name: tool.name, Description: tool.description, Parameters: tool.schema})
		respTools = append(respTools, openairesponses.Tool{Name: tool.name, Description: tool.description, Parameters: tool.schema})
	}
	toolJSON, _ := json.Marshal(respTools)
	c.branchOverhead = len(instructions) + len(toolJSON) + 512
	var model engine.Model
	var update engine.UpdateContext
	if c.Profile == DeepSeekProfile {
		effort := c.ReasoningEffort
		if effort == "" {
			effort = "high"
		}
		request := dsRequest{Model: c.Model, System: instructions, Tools: dsTools(c), MaxTokens: 32768, Stream: true, Thinking: map[string]string{"type": "enabled"}, Output: map[string]string{"effort": effort}}
		if storeprotocol.IsDeepSeekModel(c.Model) {
			request.MaxTokens = 256000
		}
		harness := true
		if d := c.DeepSeek; d != nil {
			if d.MaxTokens > 0 {
				request.MaxTokens = d.MaxTokens
			}
			request.Temperature = d.Temperature
			request.StopSequences = d.StopSequences
			if d.HarnessHeaders != nil {
				harness = *d.HarnessHeaders
			}
		}
		if effort == "off" {
			request.Thinking["type"] = "disabled"
			request.Output = nil
		}
		base := u.String()
		if strings.HasSuffix(u.Path, "/anthropic/") {
			base += "v1/"
		}
		agent := &dsModel{budget: newDSImageBudget(c.DeepSeek), images: c.dsImages(), harness: harness, client: client, endpoint: base + "messages", key: apiKey, request: request}
		model = agent
		fork := *agent
		fork.compact = true
		fork.client = &http.Client{Transport: transport, CheckRedirect: client.CheckRedirect}
		update = providerCompactHook(c, nil, nil, &fork)
	} else if c.Provider == "chat" {
		svc := openai.NewChatCompletionService(opts...)
		update = branchChatHook(c, &svc)
		model, err = chatcompletions.New(&svc, chatcompletions.Options{Model: c.Model, ReasoningEffort: openai.ReasoningEffort(c.ReasoningEffort), Instructions: instructions, ContinuationInstruction: prompts.Continuation, Tools: chatTools})
	} else {
		svc := responses.NewResponseService(opts...)
		if c.Previews != nil {
			svc.Options = append(svc.Options, option.WithJSONSet("stream", true), option.WithHeader("Accept", "text/event-stream"))
		}
		effort := responses.ReasoningEffort(c.ReasoningEffort)
		var agent *openairesponses.Model
		agent, err = openairesponses.New(&svc, openairesponses.Options{
			Model: c.Model, ReasoningEffort: effort, CacheBreakpoints: c.PromptCacheBreakpoints,
			Instructions: instructions, ContinuationInstruction: prompts.Continuation,
			Tools: respTools,
		})
		model = agent
		// Share TLS and connection pooling, but let compaction phase contexts
		// bound HTTP calls independently of the ordinary inference timeout.
		compactHTTP := &http.Client{Transport: transport, CheckRedirect: client.CheckRedirect}
		compactService := responses.NewResponseService(append(opts, option.WithHTTPClient(compactHTTP))...)
		update = autoCompact(c, &compactService, agent)
	}
	if err != nil {
		client.CloseIdleConnections()
		return nil, nil, nil, err
	}
	model = conversationModel{model}
	return model, update, client.CloseIdleConnections, nil
}

// Distinguish actual transport failures from local validation errors.
// net/http wraps both in url.Error, including invalid or oversized replies.
type modelTransportError struct{ error }

func (e *modelTransportError) Unwrap() error { return e.error }

type modelBodyReader struct{ io.Reader }

func (r modelBodyReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err != nil && err != io.EOF {
		return n, &modelTransportError{err}
	}
	return n, err
}

type boundedTransport struct {
	dsStream bool
	previews *PreviewChannel
	http.RoundTripper
	meter       *usageMeter
	idleTimeout time.Duration
}

func (t boundedTransport) CloseIdleConnections() {
	if closer, ok := t.RoundTripper.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func (t boundedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var code int
	var body []byte
	if t.meter != nil {
		a, ok := req.Context().Value(attemptKey{}).(attemptInfo)
		if !ok {
			return nil, errors.New("missing usage attribution")
		}
		finish, err := t.meter.begin(req.Context(), a)
		if err != nil {
			return nil, err
		}
		defer func() { finish(code, body) }()
	}
	var timer *time.Timer
	if t.idleTimeout > 0 {
		ctx, cancel := context.WithCancelCause(req.Context())
		defer cancel(nil)
		req = req.WithContext(ctx)
		timer = time.AfterFunc(t.idleTimeout, func() { cancel(context.DeadlineExceeded) })
		defer timer.Stop()
	}
	res, err := t.RoundTripper.RoundTrip(req)
	if err != nil {
		if cause := context.Cause(req.Context()); cause != nil {
			return nil, cause
		}
		return nil, &modelTransportError{err}
	}
	defer res.Body.Close()
	code = res.StatusCode
	var reader io.Reader = modelBodyReader{res.Body}
	if timer != nil {
		timer.Reset(t.idleTimeout)
		reader = idleReader{reader, timer, t.idleTimeout}
	}
	if (t.previews != nil || t.dsStream) && code == http.StatusOK && strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		var publisher previewPublisher
		if t.previews != nil {
			sink := &encryptedPublisher{PreviewChannel: t.previews}
			defer clear(sink.key[:])
			publisher = sink
		}
		var native *dsStream
		if t.dsStream {
			native = &dsStream{}
		}
		body, err = readModelStream(req.Context(), reader, publisher, timer, native)
		res.Header.Set("Content-Type", "application/json")
		res.Header.Del("Content-Length")
		res.ContentLength = int64(len(body))
	} else {
		body, err = io.ReadAll(io.LimitReader(reader, maxProviderBody+1))
	}
	if cause := context.Cause(req.Context()); cause != nil {
		return nil, cause
	}
	if err != nil {
		return nil, err
	}
	if len(body) > maxProviderBody {
		return nil, protocol.ErrModelProtocol
	}
	res.Body = io.NopCloser(bytes.NewReader(body))
	return res, nil
}

// The transport consumes the entire body before returning it to the SDK.
// Only actual response bytes extend the deadline, never an empty read.
type idleReader struct {
	io.Reader
	timer   *time.Timer
	timeout time.Duration
}

func (r idleReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 {
		r.timer.Reset(r.timeout)
	}
	return n, err
}

// guardedModel validates provider output without sharing state between Agent runs.
type guardedModel struct {
	images        *ImageReader
	intentEnabled bool
	engine.Model
	allowed map[string]bool
}

func (m *guardedModel) Generate(ctx context.Context, in engine.ModelInput) (engine.ModelOutput, error) {
	if in.History != nil {
		in.History = imageHistory{intentHistoryView(in.History, m.intentEnabled), m.images, in.Agent, in.LastModelInputThrough}
	}
	return m.request(ctx, in)
}

func (m *guardedModel) validate(out engine.ModelOutput) error {
	if len(out.Messages) == 0 && !out.Silent {
		return errors.New("missing assistant output")
	}
	ordinaryBytes, shellArgumentBytes, messageBytes := 0, 0, 0
	for _, msg := range out.Messages {
		ordinaryBytes += len(msg.ToolName) + len(msg.CallID)
		switch msg.Kind {
		case engine.AssistantMessage:
			messageBytes += len(msg.Payload)
			continue
		case engine.ToolCall:
			if !m.allowed[msg.ToolName] {
				return errors.New("model requested an unsupported action")
			}
			switch msg.ToolName {
			case centerprotocol.ToolSendTo:
				// A reply carries the full message, unlike ordinary tool arguments.
				messageBytes += len(msg.Payload)
				continue
			case centerprotocol.ToolExecCommand:
				shellArgumentBytes += len(msg.Payload)
				continue
			}
			if len(msg.Payload) > 24<<10 {
				return errors.New("model tool arguments too large")
			}
		default:
			return errors.New("model requested an unsupported action")
		}
		ordinaryBytes += len(msg.Payload)
	}
	// ModelState may contain encrypted reasoning replayed across many turns.
	if len(out.Messages) > 32 || ordinaryBytes > 32<<10 || messageBytes > maxProviderBody || shellArgumentBytes > maxShellArguments || len(out.ModelState) > 8<<20 {
		return errors.New("model turn output too large")
	}
	return nil
}
