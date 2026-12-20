package apphost

import (
	"encoding/json"
	"testing"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
	"github.com/akzj/zeroloop/history"
)

func TestHistoryItemFromEntry(t *testing.T) {
	user, ok := historyItemFromEntry(history.Entry{
		Seq: 1, Message: zeroloop.Message{Kind: zeroloop.UserMessage, Payload: agentcli.MarshalRecvFrom(agentcli.UserID, "hi")},
	})
	if !ok || user.Role != "user" || user.Text != "hi" || user.From != agentcli.UserID || user.Seq != 1 {
		t.Fatalf("recv_from user: %+v ok=%v", user, ok)
	}

	legacy, ok := historyItemFromEntry(history.Entry{
		Seq: 2, Message: zeroloop.Message{Kind: zeroloop.UserMessage, Payload: json.RawMessage(`"legacy hi"`)},
	})
	if !ok || legacy.Role != "user" || legacy.Text != "legacy hi" {
		t.Fatalf("legacy string user: %+v ok=%v", legacy, ok)
	}

	if _, ok := historyItemFromEntry(history.Entry{
		Seq: 3, Message: zeroloop.Message{Kind: zeroloop.AssistantMessage, Payload: json.RawMessage(`"hello"`)},
	}); ok {
		t.Fatal("plain assistant text is not a user-facing channel")
	}
	if _, ok := historyItemFromEntry(history.Entry{
		Seq: 4, Message: zeroloop.Message{Kind: zeroloop.Wait},
	}); ok {
		t.Fatal("wait should be skipped")
	}

	tool, ok := historyItemFromEntry(history.Entry{
		Seq: 5, Message: zeroloop.Message{Kind: zeroloop.ToolCall, ToolName: "run_bash", CallID: "c1"},
	})
	if !ok || tool.Role != "tool" || tool.Tool != "run_bash" {
		t.Fatalf("tool: %+v ok=%v", tool, ok)
	}

	sendUser, _ := json.Marshal(agentcli.SendToRequest{To: agentcli.UserID, Text: "summary body"})
	sendItem, ok := historyItemFromEntry(history.Entry{
		Seq: 6, Message: zeroloop.Message{Kind: zeroloop.ToolCall, ToolName: agentcli.SendToTool, CallID: "s1", Payload: sendUser},
	})
	if !ok || sendItem.Role != "agent" || sendItem.Text != "summary body" || sendItem.To != agentcli.UserID {
		t.Fatalf("send_to user: %+v ok=%v", sendItem, ok)
	}
	if _, ok := historyItemFromEntry(history.Entry{
		Seq: 7, Message: zeroloop.Message{Kind: zeroloop.ToolResult, CallID: "s1", Payload: json.RawMessage(`{"to":"user","status":"delivered"}`)},
	}); ok {
		t.Fatal("send_to result should be skipped")
	}

	sendPeer, _ := json.Marshal(agentcli.SendToRequest{To: "peer", Text: "hi peer"})
	peerOut, ok := historyItemFromEntry(history.Entry{
		Seq: 8, Message: zeroloop.Message{Kind: zeroloop.ToolCall, ToolName: agentcli.SendToTool, CallID: "s2", Payload: sendPeer},
	})
	if !ok || peerOut.Role != "system" || peerOut.Text != "send_to peer: hi peer" {
		t.Fatalf("send_to peer: %+v ok=%v", peerOut, ok)
	}

	peerIn, ok := historyItemFromEntry(history.Entry{
		Seq: 9, Message: zeroloop.Message{Kind: zeroloop.ExternalEvent, Payload: agentcli.MarshalRecvFrom("bash", "from peer")},
	})
	if !ok || peerIn.Role != "system" || peerIn.From != "bash" {
		t.Fatalf("recv_from peer: %+v ok=%v", peerIn, ok)
	}

	legacyPeer, ok := historyItemFromEntry(history.Entry{
		Seq: 10, Message: zeroloop.Message{Kind: zeroloop.ExternalEvent, Payload: json.RawMessage(`{"type":"agent_message","from":"old","text":"hi"}`)},
	})
	if !ok || legacyPeer.From != "old" {
		t.Fatalf("legacy agent_message: %+v ok=%v", legacyPeer, ok)
	}
}

func TestHistoryMarksOnlySynchronousBashResult(t *testing.T) {
	for _, test := range []struct {
		raw  string
		sync bool
	}{
		{`{"job_id":"job_sync","name":"quick","status":"stopped","sync":true,"exit_code":0}`, true},
		{`{"job_id":"job_async","name":"slow","status":"running","async":true}`, false},
	} {
		item, ok := historyItemFromEntry(history.Entry{Seq: 1, Message: zeroloop.Message{
			Kind: zeroloop.ToolResult, CallID: "c1", Payload: json.RawMessage(test.raw),
		}})
		if !ok || item.CallID != "c1" || item.Sync != test.sync {
			t.Fatalf("projection: %+v ok=%v", item, ok)
		}
		if test.sync && (item.Tool != agentcli.BashTool || item.Text != "quick" || item.JobID != "job_sync" || item.Status != "同步完成" || item.ExitCode == nil || *item.ExitCode != 0) {
			t.Fatalf("sync result: %+v", item)
		}
	}
}
