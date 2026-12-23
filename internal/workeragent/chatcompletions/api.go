// Package chatcompletions adapts OpenAI-compatible Chat Completions APIs
// (including DeepSeek) to zeroloop.Model.
package chatcompletions

import (
	"context"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
)

// Client is the Chat Completions surface used by the adapter.
type Client interface {
	New(context.Context, openai.ChatCompletionNewParams, ...option.RequestOption) (*openai.ChatCompletion, error)
}

type Tool struct {
	Name        string
	Description string
	Parameters  map[string]any
	Async       bool
}

type Options struct {
	Model string
	// ReasoningEffort is omitted when empty, leaving the provider default.
	ReasoningEffort         openai.ReasoningEffort
	Instructions            string
	ContinuationInstruction string
	WaitToolName            string
	Tools                   []Tool
	// BackgroundReceipts emits a pending tool receipt when an async tool has no
	// result yet, then delivers the real result as a background_tool_result event.
	BackgroundReceipts bool
}
