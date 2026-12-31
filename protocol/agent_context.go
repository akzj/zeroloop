package protocol

// ContextBoundary describes an end of an interval, without disclosing summary text.
type ContextBoundary struct {
	Through uint64 `json:"through"`
	Reply   string `json:"reply,omitempty"`
}

// AgentContext contains token counts reported by the provider for the last
// response on the current context, along with configured Worker limits.
type AgentContext struct {
	Boundaries      []ContextBoundary `json:"boundaries,omitempty"`
	AgentID         AgentID           `json:"agent_id"`
	Model           string            `json:"model,omitempty"`
	InputTokens     int64             `json:"input_tokens"`
	OutputTokens    int64             `json:"output_tokens"`
	TotalTokens     int64             `json:"total_tokens"`
	CachedTokens    *int64            `json:"cached_tokens,omitempty"`
	ReasoningTokens *int64            `json:"reasoning_tokens,omitempty"`
	ContextWindow   int64             `json:"context_window,omitempty"`
	AutoCompact     int64             `json:"auto_compact_limit,omitempty"`
}
