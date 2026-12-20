package apphost

import (
	"fmt"
	"os"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/chatcompletions"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/cliconfig"
	"github.com/akzj/zeroloop/openairesponses"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
)

const Instructions = `You are a local Bash agent. Use run_bash to run a named command in the working directory.
run_bash requires a short name the user can recognize (for example read-config or
start-server) and a command. If the command finishes quickly, run_bash returns the
result directly (stdout/stderr/exit, sync=true). If it takes longer, you get a
job_id with async=true while the job keeps running. Use list_jobs to see job_id,
name, and status. Use read_job with job_id (and optional stdout/stderr offset and
size) to inspect output while a job is running or after it stops. When an async
job stops, you receive a job_finished external event with exit metadata; read_job
still has the buffered stdout/stderr.

Messaging: inbound events use recv_from
({"type":"recv_from","from":"user"|"<agent_id>","text":"..."}). Outbound messaging
has exactly one channel: the send_to tool. Call send_to(to="user", text=...) for
every reply the human must see (answers, status, questions, errors). Call
send_to(to=<agent_id>, text=...) to message another agent. Plain assistant/model
text is never delivered to the user or to other agents — if you do not call
send_to, nobody receives your words. Do not rely on free-form assistant text as a
substitute for send_to.

After send_to or starting jobs, continue if you have more work. When you have no
work until the next event, call wait last. You may send tool calls before wait,
but never call wait before other tool calls. Never claim a command succeeded
until you see a sync result, job_finished, or read_job status stopped with a
successful exit.`

const Continuation = "Continue the current agent run. Reminder: send_to is the only outbound message channel; plain assistant text is not delivered to the user. If you have no remaining action before a new event, call wait last."

// SendToToolDesc is the shared tool description for chat and responses adapters.
const SendToToolDesc = `ONLY outbound message channel. Deliver text with send_to; plain assistant text is never sent to the user or peers. to="user" reaches the human (CLI/WebUI); to=<agent_id> reaches that agent. Put every user-visible answer, status, question, or error in send_to(to="user", text=...).`

type ClientFactories struct {
	Responses func(cliconfig.Responses) (openairesponses.Client, error)
	Chat      func(cliconfig.Chat) (chatcompletions.Client, error)
}

func DefaultClients() ClientFactories {
	return ClientFactories{Responses: NewResponsesClient, Chat: NewChatClient}
}

func toolSchemas() (bash, listJobs, readJob, sendTo, wait map[string]any) {
	bash = map[string]any{
		"type": "object", "additionalProperties": false,
		"required": []string{"name", "command"},
		"properties": map[string]any{
			"name":    map[string]any{"type": "string", "description": "Short label for the job (what it is doing)."},
			"command": map[string]any{"type": "string", "description": "Bash command to run."},
		},
	}
	listJobs = map[string]any{
		"type": "object", "additionalProperties": false, "properties": map[string]any{}, "required": []string{},
	}
	readJob = map[string]any{
		"type": "object", "additionalProperties": false,
		"required": []string{"job_id", "stdout_offset", "stdout_size", "stderr_offset", "stderr_size"},
		"properties": map[string]any{
			"job_id":        map[string]any{"type": "string"},
			"stdout_offset": map[string]any{"type": "integer", "minimum": 0, "description": "Byte offset into stdout; use 0 for the start."},
			"stdout_size":   map[string]any{"type": "integer", "minimum": 0, "description": "Max stdout bytes to return; 0 means through the end."},
			"stderr_offset": map[string]any{"type": "integer", "minimum": 0, "description": "Byte offset into stderr; use 0 for the start."},
			"stderr_size":   map[string]any{"type": "integer", "minimum": 0, "description": "Max stderr bytes to return; 0 means through the end."},
		},
	}
	sendTo = map[string]any{
		"type": "object", "additionalProperties": false,
		"required": []string{"to", "text"},
		"properties": map[string]any{
			"to": map[string]any{
				"type":        "string",
				"description": `Required recipient id. "user" = human (only way the human sees your words). Otherwise an existing agent_id.`,
			},
			"text": map[string]any{"type": "string", "description": "Message body. This is what the recipient actually receives."},
		},
	}
	wait = map[string]any{
		"type": "object", "additionalProperties": false, "properties": map[string]any{},
		"required": []string{},
	}
	return bash, listJobs, readJob, sendTo, wait
}

func NewModelFromLLM(llm cliconfig.LLM, modelOverride string, clients ClientFactories) (zeroloop.Model, error) {
	modelName := modelOverride
	if modelName == "" {
		modelName = llm.Model
	}
	if modelName == "" {
		modelName = DefaultModelName(llm.Provider)
	}
	bashTool, listJobsTool, readJobTool, sendToTool, waitParams := toolSchemas()
	switch llm.Provider {
	case cliconfig.ProviderChat:
		if clients.Chat == nil {
			return nil, fmt.Errorf("chat provider is not configured")
		}
		client, err := clients.Chat(cliconfig.Chat{Endpoint: cliconfig.Endpoint{
			Model: llm.Model, BaseURL: llm.BaseURL, APIKeyEnv: llm.APIKeyEnv,
			BackgroundReceipts: llm.BackgroundReceipts,
		}})
		if err != nil {
			return nil, err
		}
		return chatcompletions.New(client, chatcompletions.Options{
			Model: modelName, Instructions: Instructions, ContinuationInstruction: Continuation,
			WaitToolName: "wait", BackgroundReceipts: llm.BackgroundReceipts,
			Tools: []chatcompletions.Tool{
				{Name: agentcli.BashTool, Description: "Run a named Bash command. Returns the result if it finishes quickly; otherwise returns job_id and continues asynchronously.", Async: true, Parameters: bashTool},
				{Name: agentcli.ListJobsTool, Description: "List jobs with job_id, name, and status.", Parameters: listJobsTool},
				{Name: agentcli.ReadJobTool, Description: "Read one job's status and a stdout/stderr window. Always pass stdout/stderr offset and size (0 size means through the end).", Parameters: readJobTool},
				{Name: agentcli.SendToTool, Description: SendToToolDesc, Parameters: sendToTool},
				{Name: "wait", Description: "Yield until the next external event. Call last in the response.", Parameters: waitParams},
			},
		})
	case cliconfig.ProviderResponses:
		if clients.Responses == nil {
			return nil, fmt.Errorf("responses provider is not configured")
		}
		client, err := clients.Responses(cliconfig.Responses{
			Endpoint: cliconfig.Endpoint{
				Model: llm.Model, BaseURL: llm.BaseURL, APIKeyEnv: llm.APIKeyEnv,
				BackgroundReceipts: llm.BackgroundReceipts,
			},
			RemoteStoreResponses: llm.RemoteStoreResponses,
		})
		if err != nil {
			return nil, err
		}
		return openairesponses.New(client, openairesponses.Options{
			RemoteStoreResponses: llm.RemoteStoreResponses,
			Model:                modelName, Instructions: Instructions, ContinuationInstruction: Continuation,
			WaitToolName: "wait", BackgroundReceipts: llm.BackgroundReceipts,
			Tools: []openairesponses.Tool{
				{Name: agentcli.BashTool, Description: "Run a named Bash command. Returns the result if it finishes quickly; otherwise returns job_id and continues asynchronously.", Async: true, Parameters: bashTool},
				{Name: agentcli.ListJobsTool, Description: "List jobs with job_id, name, and status.", Parameters: listJobsTool},
				{Name: agentcli.ReadJobTool, Description: "Read one job's status and a stdout/stderr window. Always pass stdout/stderr offset and size (0 size means through the end).", Parameters: readJobTool},
				{Name: agentcli.SendToTool, Description: SendToToolDesc, Parameters: sendToTool},
				{Name: "wait", Description: "Yield until the next external event. Call last in the response.", Parameters: waitParams},
			},
		})
	default:
		return nil, fmt.Errorf("unsupported llm provider %q", llm.Provider)
	}
}

func BuildRouter(settings cliconfig.Config, modelOverride string, clients ClientFactories) (*ModelRouter, string, error) {
	defaultID := settings.ResolveDefaultLLMID()
	profiles := settings.Profiles()
	models := make(map[string]zeroloop.Model, len(profiles))
	var firstErr error
	for _, llm := range profiles {
		override := ""
		if llm.ID == defaultID {
			override = modelOverride
		}
		model, err := NewModelFromLLM(llm, override, clients)
		if err != nil {
			if llm.ID == defaultID {
				return nil, "", err
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("llm %q unavailable: %w", llm.ID, err)
			}
			continue
		}
		models[llm.ID] = model
	}
	fallback := models[defaultID]
	if fallback == nil {
		if firstErr != nil {
			return nil, "", firstErr
		}
		return nil, "", fmt.Errorf("default llm %q is not available", defaultID)
	}
	router := NewModelRouter(fallback)
	for id, model := range models {
		router.RegisterLLM(id, model)
	}
	return router, defaultID, nil
}

func openaiOptions(endpoint cliconfig.Endpoint, label string) ([]option.RequestOption, error) {
	var options []option.RequestOption
	if endpoint.BaseURL != "" {
		options = append(options, option.WithBaseURL(endpoint.BaseURL))
	}
	if endpoint.APIKeyEnv != "" {
		key := os.Getenv(endpoint.APIKeyEnv)
		if key == "" {
			return nil, fmt.Errorf("configured %s provider requires %s", label, endpoint.APIKeyEnv)
		}
		options = append(options, option.WithAPIKey(key))
	}
	return options, nil
}

func NewResponsesClient(settings cliconfig.Responses) (openairesponses.Client, error) {
	options, err := openaiOptions(settings.Endpoint, "Responses")
	if err != nil {
		return nil, err
	}
	client := openai.NewClient(options...)
	return &client.Responses, nil
}

func NewChatClient(settings cliconfig.Chat) (chatcompletions.Client, error) {
	options, err := openaiOptions(settings.Endpoint, "chat")
	if err != nil {
		return nil, err
	}
	client := openai.NewClient(options...)
	return &client.Chat.Completions, nil
}

func DefaultModelName(provider string) string {
	if model := os.Getenv("OPENAI_MODEL"); model != "" {
		return model
	}
	if provider == cliconfig.ProviderChat {
		if model := os.Getenv("DEEPSEEK_MODEL"); model != "" {
			return model
		}
		return "deepseek-chat"
	}
	return "gpt-6-astra"
}

func LoadConfig(path string) (cliconfig.Config, error) {
	if path != "" {
		return cliconfig.Read(path)
	}
	path, err := cliconfig.DefaultPath()
	if err != nil {
		return cliconfig.Config{}, err
	}
	config, err := cliconfig.Read(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cliconfig.Config{}, nil
		}
		return cliconfig.Config{}, err
	}
	return config, nil
}
