package modelinput

import (
	"context"
	"slices"

	cp "github.com/akzj/zeroloop/internal/centerprotocol"
)

// Skill is scoped to a single inference, never to a shared model adapter.
type Skill struct {
	Text             string
	CanDelegate      bool
	CanMessageParent bool
}
type skillKey struct{}

func WithSkill(ctx context.Context, s Skill) context.Context {
	return context.WithValue(ctx, skillKey{}, s)
}
func Current(ctx context.Context) Skill { s, _ := ctx.Value(skillKey{}).(Skill); return s }

func VisibleTools[T any](ctx context.Context, tools []T, name func(T) string) []T {
	skill := Current(ctx)
	if skill.CanDelegate {
		return tools
	}
	return slices.DeleteFunc(slices.Clone(tools), func(t T) bool {
		switch name(t) {
		case cp.ToolSendTo, "send_message":
			return !skill.CanMessageParent
		case cp.ToolSpawnAgent, cp.ToolListAgents:
			return true
		}
		return false
	})
}
