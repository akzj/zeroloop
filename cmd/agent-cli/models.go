package main

import (
	"fmt"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/chatcompletions"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/cliconfig"
	"github.com/akzj/zeroloop/openairesponses"
	"github.com/openai/openai-go/v4"
)

func toolSchemas() (bash, listJobs, readJob, wait map[string]any) {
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
	wait = map[string]any{
		"type": "object", "additionalProperties": false, "properties": map[string]any{},
		"required": []string{},
	}
	return bash, listJobs, readJob, wait
}

func newModelFromLLM(llm cliconfig.LLM, modelOverride string, clients clientFactories) (zeroloop.Model, error) {
	modelName := modelOverride
	if modelName == "" {
		modelName = llm.Model
	}
	if modelName == "" {
		modelName = defaultModel(llm.Provider)
	}
	bashTool, listJobsTool, readJobTool, waitParams := toolSchemas()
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
			Model: modelName, Instructions: instructions, ContinuationInstruction: continuation,
			WaitToolName: "wait", BackgroundReceipts: llm.BackgroundReceipts,
			Tools: []chatcompletions.Tool{
				{Name: agentcli.BashTool, Description: "Start a named Bash job; returns job_id immediately.", Async: true, Parameters: bashTool},
				{Name: agentcli.ListJobsTool, Description: "List jobs with job_id, name, and status.", Parameters: listJobsTool},
				{Name: agentcli.ReadJobTool, Description: "Read one job's status and a stdout/stderr window. Always pass stdout/stderr offset and size (0 size means through the end).", Parameters: readJobTool},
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
			Model:                modelName, Instructions: instructions, ContinuationInstruction: continuation,
			WaitToolName: "wait", BackgroundReceipts: llm.BackgroundReceipts,
			Tools: []openairesponses.Tool{
				{Name: agentcli.BashTool, Description: "Start a named Bash job; returns job_id immediately.", Async: true, Parameters: bashTool},
				{Name: agentcli.ListJobsTool, Description: "List jobs with job_id, name, and status.", Parameters: listJobsTool},
				{Name: agentcli.ReadJobTool, Description: "Read one job's status and a stdout/stderr window. Always pass stdout/stderr offset and size (0 size means through the end).", Parameters: readJobTool},
				{Name: "wait", Description: "Yield until the next external event. Call last in the response.", Parameters: waitParams},
			},
		})
	default:
		return nil, fmt.Errorf("unsupported llm provider %q", llm.Provider)
	}
}

func buildRouter(settings cliconfig.Config, modelOverride string, clients clientFactories) (*modelRouter, string, error) {
	defaultID := settings.ResolveDefaultLLMID()
	profiles := settings.Profiles()
	models := make(map[string]zeroloop.Model, len(profiles))
	var firstErr error
	for _, llm := range profiles {
		override := ""
		if llm.ID == defaultID {
			override = modelOverride
		}
		model, err := newModelFromLLM(llm, override, clients)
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
	router := newModelRouter(fallback)
	for id, model := range models {
		router.RegisterLLM(id, model)
	}
	_ = firstErr // non-default LLM failures are soft until :new-agent selects them
	return router, defaultID, nil
}

func newResponsesClient(settings cliconfig.Responses) (openairesponses.Client, error) {
	options, err := openaiOptions(settings.Endpoint, "Responses")
	if err != nil {
		return nil, err
	}
	client := openai.NewClient(options...)
	return &client.Responses, nil
}

func newChatClient(settings cliconfig.Chat) (chatcompletions.Client, error) {
	options, err := openaiOptions(settings.Endpoint, "chat")
	if err != nil {
		return nil, err
	}
	client := openai.NewClient(options...)
	return &client.Chat.Completions, nil
}
