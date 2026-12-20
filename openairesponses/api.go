// Package openairesponses adapts the OpenAI Responses API to zeroloop.Model.
package openairesponses

import (
	"context"

	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/responses"
)

// Client is the Responses SDK surface used by the adapter.
type Client interface {
	New(context.Context, responses.ResponseNewParams, ...option.RequestOption) (*responses.Response, error)
}

type Tool struct {
	Name        string
	Description string
	Parameters  map[string]any
	Async       bool
}

type Options struct {
	Model                   string
	Instructions            string
	ContinuationInstruction string
	WaitToolName            string
	Tools                   []Tool
	// BackgroundReceipts permits an immediate job receipt when a provider
	// emits a synchronous call for a tool declared asynchronous.
	BackgroundReceipts bool
}
