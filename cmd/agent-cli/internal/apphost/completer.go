package apphost

import (
	"context"
	"fmt"

	"github.com/akzj/zeroloop/chatcompletions"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/cliconfig"
	"github.com/akzj/zeroloop/compact"
	"github.com/openai/openai-go/v4"
)

// chatCompleter is a no-tools Completer backed by Chat Completions.
type chatCompleter struct {
	client chatcompletions.Client
	model  string
}

func (a *App) newCompleter(llmID string) (compact.Completer, error) {
	llm, err := a.Settings.LLM(llmID)
	if err != nil {
		return nil, err
	}
	modelName := llm.Model
	if llmID == a.DefaultLLMID && a.ModelOverride != "" {
		modelName = a.ModelOverride
	}
	if modelName == "" {
		modelName = DefaultModelName(llm.Provider)
	}
	// Always use chat completions for compact phases (no tools), even when the
	// agent runtime uses Responses.
	endpoint := cliconfig.Chat{Endpoint: cliconfig.Endpoint{
		Model: llm.Model, BaseURL: llm.BaseURL, APIKeyEnv: llm.APIKeyEnv,
	}}
	factory := a.Clients.Chat
	if factory == nil {
		factory = NewChatClient
	}
	client, err := factory(endpoint)
	if err != nil {
		return nil, fmt.Errorf("compact completer: %w", err)
	}
	return &chatCompleter{client: client, model: modelName}, nil
}

func (c *chatCompleter) Complete(ctx context.Context, system, user string, maxTokens int) (string, error) {
	params := openai.ChatCompletionNewParams{
		Model: c.model,
		Messages: []openai.ChatCompletionMessageParamUnion{
			openai.SystemMessage(system),
			openai.UserMessage(user),
		},
	}
	if maxTokens > 0 {
		params.MaxTokens = openai.Int(int64(maxTokens))
	}
	completion, err := c.client.New(ctx, params)
	if err != nil {
		return "", err
	}
	if completion == nil || len(completion.Choices) == 0 {
		return "", fmt.Errorf("compact: empty completion")
	}
	return completion.Choices[0].Message.Content, nil
}
