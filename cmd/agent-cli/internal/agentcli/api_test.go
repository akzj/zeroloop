package agentcli_test

import (
	"encoding/json"
	"testing"

	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
)

func TestParseRecvFrom(t *testing.T) {
	ev, ok := agentcli.ParseRecvFrom(agentcli.MarshalRecvFrom(agentcli.UserID, "hi"))
	if !ok || ev.Type != agentcli.RecvFromType || ev.From != agentcli.UserID || ev.Text != "hi" {
		t.Fatalf("recv_from user: %+v ok=%v", ev, ok)
	}
	ev, ok = agentcli.ParseRecvFrom(agentcli.MarshalRecvFrom("peer", "yo"))
	if !ok || ev.From != "peer" || ev.Text != "yo" {
		t.Fatalf("recv_from peer: %+v ok=%v", ev, ok)
	}
	ev, ok = agentcli.ParseRecvFrom(json.RawMessage(`"plain"`))
	if !ok || ev.From != agentcli.UserID || ev.Text != "plain" {
		t.Fatalf("legacy string: %+v ok=%v", ev, ok)
	}
	ev, ok = agentcli.ParseRecvFrom(json.RawMessage(`{"type":"agent_message","from":"old","text":"x"}`))
	if !ok || ev.From != "old" || ev.Text != "x" {
		t.Fatalf("legacy agent_message: %+v ok=%v", ev, ok)
	}
	if _, ok := agentcli.ParseRecvFrom(json.RawMessage(`{"type":"job_finished"}`)); ok {
		t.Fatal("job_finished must not parse as recv_from")
	}
}
