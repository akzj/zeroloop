package main

import (
	"context"
	"fmt"
	"sync"

	"github.com/akzj/zeroloop"
)

// modelRouter picks a per-agent model adapter.
type modelRouter struct {
	mu       sync.RWMutex
	byAgent  map[zeroloop.AgentID]zeroloop.Model
	byLLMID  map[string]zeroloop.Model
	fallback zeroloop.Model
}

func newModelRouter(fallback zeroloop.Model) *modelRouter {
	return &modelRouter{
		byAgent:  make(map[zeroloop.AgentID]zeroloop.Model),
		byLLMID:  make(map[string]zeroloop.Model),
		fallback: fallback,
	}
}

func (r *modelRouter) RegisterLLM(id string, model zeroloop.Model) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.byLLMID[id] = model
}

func (r *modelRouter) BindAgent(agent zeroloop.AgentID, llmID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	model, ok := r.byLLMID[llmID]
	if !ok {
		return fmt.Errorf("llm %q is not registered", llmID)
	}
	r.byAgent[agent] = model
	return nil
}

func (r *modelRouter) Generate(ctx context.Context, input zeroloop.ModelInput) (zeroloop.ModelOutput, error) {
	r.mu.RLock()
	model := r.byAgent[input.Agent.AgentID]
	if model == nil {
		model = r.fallback
	}
	r.mu.RUnlock()
	if model == nil {
		return zeroloop.ModelOutput{}, fmt.Errorf("no model configured for agent %q", input.Agent.AgentID)
	}
	return model.Generate(ctx, input)
}
