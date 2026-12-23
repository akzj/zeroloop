package centernotifyunix

import (
	"testing"

	"github.com/akzj/zeroloop/internal/centerprotocol"
)

func TestNotifyDoesNotBlockOrRequireDurability(t *testing.T) {
	n := new(localNotify)
	ch, cancel := n.Subscribe()
	n.Hint(centerprotocol.DispatchHint{ExecutorID: "a"})
	n.Hint(centerprotocol.DispatchHint{ExecutorID: "b"}) // Subscriber is full; later hint is dropped.
	if hint := <-ch; hint.ExecutorID != "a" {
		t.Fatalf("hint = %+v", hint)
	}
	cancel()
	cancel()
	if _, ok := <-ch; ok {
		t.Fatal("expected a closed subscription")
	}
}
