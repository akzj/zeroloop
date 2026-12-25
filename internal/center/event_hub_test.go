package center

import (
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/event"
)

func TestAgentHubScopeCoalescingAndReconnect(t *testing.T) {
	h := newEventHub(nil)
	h.connected(true)
	a, stopA := h.subscribe(centerprotocol.ChatRef{WorkspaceID: "ws", AgentID: "a"})
	b, stopB := h.subscribe(centerprotocol.ChatRef{WorkspaceID: "ws", AgentID: "b"})
	other, stopOther := h.subscribe(centerprotocol.ChatRef{WorkspaceID: "other", AgentID: "a"})
	hint := event.Event{Type: event.ChatMessageCreated, WorkspaceID: "ws", AgentID: "a"}
	h.notify(hint)
	h.notify(hint)
	if len(a) != 1 || len(b) != 0 || len(other) != 0 {
		t.Fatal("duplicate or unrelated wakeup")
	}
	<-a
	h.notify(event.Event{Type: event.ChatReceiptUpdated, WorkspaceID: "ws"})
	if len(a) != 1 || len(b) != 1 || len(other) != 0 {
		t.Fatal("receipt scope")
	}
	stopA()
	stopB()
	h.connected(false)
	if len(other) != 1 || h.interval() != time.Second {
		t.Fatal("missing fallback")
	}
	<-other
	h.connected(true)
	if len(other) != 1 || h.interval() != 30*time.Second {
		t.Fatal("missing resync")
	}
	stopOther()
	if len(h.agents) != 0 {
		t.Fatal("leaked subscriptions")
	}
}

func TestExecutorOverlapAndUnsubscribe(t *testing.T) {
	h := newEventHub(nil)
	old, stop := h.subscribeExecutor("node")
	current, finish := h.subscribeExecutor("node")
	defer finish()
	e := event.Event{Type: event.JobAvailable, ExecutorID: "node"}
	h.notify(e)
	h.notify(e)
	if len(old) != 1 || len(current) != 1 {
		t.Fatal("missing or duplicate wakeup")
	}
	<-old
	<-current
	stop()
	h.notify(e)
	if len(old) != 0 || len(current) != 1 {
		t.Fatal("old session still registered or replacement lost")
	}
}

func TestInboxAndCancelRouting(t *testing.T) {
	h := newEventHub(nil)
	a, stopA := h.subscribeID(h.workers, "a")
	b, stopB := h.subscribeID(h.workers, "b")
	c, stopC := h.subscribeCancel("job")
	d, stopD := h.subscribeCancel("other")
	h.notify(event.Event{Type: event.InboxAvailable, WorkerID: "b"})
	if len(a) != 0 || len(b) != 1 {
		t.Fatal("bound inbox routing")
	}
	<-b
	h.notify(event.Event{Type: event.InboxAvailable})
	if len(a) != 1 || len(b) != 1 {
		t.Fatal("unassigned workspace not offered")
	}
	h.notify(event.Event{Type: event.JobCancelRequested, JobID: "job"})
	if len(c) != 1 || len(d) != 0 {
		t.Fatal("wrong job notified")
	}
	<-c
	h.connected(false)
	if len(c) != 1 || len(d) != 1 {
		t.Fatal("missing cancel reconciliation")
	}
	stopA()
	stopB()
	stopC()
	stopD()
	if len(h.cancellations)+len(h.workers) != 0 {
		t.Fatal("subscriptions leaked")
	}
}

func TestJobReaderRoutingAndRecovery(t *testing.T) {
	h := newEventHub(nil)
	reader, stop := h.subscribeID(h.jobReaders, "job")
	cancel, release := h.subscribeCancel("job")
	defer release()
	h.notify(event.Event{Type: event.JobStateChanged, JobID: "other"})
	if len(reader) != 0 {
		t.Fatal("unrelated job woke reader")
	}
	for _, kind := range []event.Type{event.JobStateChanged, event.JobOutputUpdated} {
		for range 2 {
			h.notify(event.Event{Type: kind, JobID: "job"})
		}
		if len(reader) != 1 || len(cancel) != 0 {
			t.Fatal("wrong wake group", kind)
		}
		<-reader
	}
	for _, up := range []bool{false, true} {
		h.connected(up)
		if len(reader) != 1 {
			t.Fatal("reader missed stream transition")
		}
		<-reader
	}
	stop()
	if len(h.jobReaders) != 0 {
		t.Fatal("job watcher leaked")
	}
}
