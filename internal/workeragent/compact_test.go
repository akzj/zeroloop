package workeragent

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/protocol"
)

func TestResponsesSessionCompactsAtThreshold(t *testing.T) {
	for _, manual := range []bool{false, true} {
		t.Run(fmt.Sprintf("manual=%v", manual), func(t *testing.T) { testCompact(t, manual) })
	}
}

func testCompact(t *testing.T, manual bool) {
	var requests atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model     string
			Store     *bool
			Input     json.RawMessage
			Reasoning struct{ Effort string }
			Tools     []struct {
				Strict     bool
				Parameters struct{ Required json.RawMessage }
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			http.Error(w, "bad JSON", 400)
			return
		}
		if r.URL.Path != "/v1/responses" || body.Model != "fixture" || body.Store == nil || *body.Store ||
			body.Reasoning.Effort != "medium" {
			t.Error("chat and compaction must use the configured Responses client")
		}
		n := requests.Add(1)
		text, tokens := "answer", 9
		switch n {
		case 6:
			tokens = 10
		case 7:
			input := string(body.Input)
			if !strings.HasPrefix(input, "[") || !strings.Contains(input, "old-one") || !strings.Contains(input, "recent-six") || strings.Contains(input, "next-turn") == manual {
				t.Error("intent must replay the original active conversation including any new input")
			}
			text = `{"intent":"preserve middle"}`
		case 8:
			var input string
			var prompt struct {
				Intent string
				Blocks []struct {
					Content   string
					Protected bool
					Reason    string `json:"protection_reason"`
				}
			}
			if json.Unmarshal(body.Input, &input) != nil || json.Unmarshal([]byte(input), &prompt) != nil {
				t.Error("invalid compaction prompt")
			}
			if prompt.Intent != "preserve middle" {
				t.Error("missing agent intent")
			}
			found := false
			for _, block := range prompt.Blocks {
				if strings.Contains(block.Content, "next-turn") {
					found = block.Protected && block.Reason == "new_input"
				}
				if strings.Contains(block.Content, "recent-six") && block.Protected {
					t.Error("already processed recent input was protected")
				}
			}
			if !manual && !found {
				t.Error("next-turn was not marked as protected new input")
			}
			text = `{"blocks_to_remove":["1","7"],"summary":"saved memory"}`
		case 9:
			input := string(body.Input)
			if !strings.Contains(input, "saved memory") || !strings.Contains(input, "recent-six") ||
				!strings.Contains(input, "next-turn") || !strings.Contains(input, "keep-middle") || strings.Contains(input, "old-one") || strings.Contains(input, "old-three") {
				t.Error("the next turn must replay only the selected history and summary")
			}
		}
		output := fmt.Sprintf(`{"type":"message","content":[{"type":"output_text","text":%q}]}`, text)
		if n != 7 && n != 8 {
			if len(body.Tools) != 1 || !body.Tools[0].Strict || string(body.Tools[0].Parameters.Required) != "[]" {
				t.Error("strict wait tool must declare an empty required list")
			}
			output += fmt.Sprintf(`,{"type":"function_call","call_id":"call_%d","name":"wait","arguments":"{}"}`, n)
		} else if len(body.Tools) != 0 {
			t.Error("compaction must not expose tools")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"r%d","status":"completed","output":[%s],"usage":{"total_tokens":%d}}`, n, output, tokens)
	}))
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	limit := int64(10)
	if manual {
		limit = 0
	}
	result := make(chan string, 2)
	session, err := Open(ctx, Config{
		Provider: "responses", BaseURL: srv.URL + "/v1", Model: "fixture", ReasoningEffort: "medium",
		CAFile: ca, Timeout: 5 * time.Second, AutoCompactLimit: limit,
		OnStateChange: func(change protocol.AgentStateChange) {
			if change.CompactResult != "" {
				result <- change.CompactResult
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(ctx)
	for _, text := range []string{"old-one", "keep-middle", "old-three", "keep-four", "keep-five", "recent-six", "next-turn"} {
		if manual && text == "next-turn" {
			ref := protocol.AgentRef{WorkspaceID: "ws", AgentID: "agent"}
			if got := session.RequestCompact(ctx, ref); got != "accepted" {
				t.Fatalf("compact: %s", got)
			}
			select {
			case outcome := <-result:
				if outcome != "compacted" {
					t.Fatalf("outcome=%s", outcome)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("missing manual result")
			}
			if got := requests.Load(); got != 8 {
				t.Fatalf("requests after manual compact: %d", got)
			}
		}
		if reply, err := session.testMessage(ctx, "ws", "agent", text, centerpolicy.Subject{}); err != nil || reply != "answer" {
			t.Fatalf("%s: reply=%q err=%v", text, reply, err)
		}
	}
	if got := requests.Load(); got != 9 {
		t.Fatalf("got %d Responses calls, want 7 turns and two IGC calls", got)
	}
}
