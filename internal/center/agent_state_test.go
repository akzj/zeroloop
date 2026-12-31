package center

import (
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/protocol"
	"testing"
)

func TestAgentStateOverflowEndsOnlySlowSubscription(t *testing.T) {
	var broker agentStateBroker
	user := centerpolicy.Subject{ID: "user"}
	slow, detach := broker.subscribe(user)
	fast, stop := broker.subscribe(user)
	for i := 0; i <= cap(slow); i++ {
		broker.publish(user, protocol.AgentStateChange{State: protocol.AgentThinking})
		select {
		case update, ok := <-fast:
			if !ok || update.State != protocol.AgentThinking {
				t.Fatal("healthy subscriber lost update")
			}
		default:
			t.Fatal("missing update")
		}
	}
	for i := 0; i < cap(slow); i++ {
		<-slow
	}
	select {
	case _, ok := <-slow:
		if ok {
			t.Fatal("slow stream still open")
		}
	default:
		t.Fatal("overflow did not disconnect slow subscriber")
	}
	detach()
	broker.publish(user, protocol.AgentStateChange{State: protocol.AgentStopped})
	select {
	case update := <-fast:
		if update.State != protocol.AgentStopped {
			t.Fatal("missing stop")
		}
	default:
		t.Fatal("healthy stream disconnected")
	}
	stop()
	if len(broker.streams) != 0 {
		t.Fatal("subscriptions not cleaned up")
	}
}
