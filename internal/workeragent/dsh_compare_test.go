package workeragent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/protocol"
)

// Compare visible behavior, not raw private blocks. DSH runs in a fresh
// temporary workspace. ZeroLoop is given equivalent synthetic Executor data.
func TestLiveDSHComparison(t *testing.T) {
	if os.Getenv("ZEROLOOP_DSH_COMPARE") != "1" {
		t.Skip("paid DSH comparison disabled")
	}
	key := os.Getenv("OPENAI_API_KEY")
	if key == "" {
		t.Fatal("OPENAI_API_KEY is required")
	}
	localPatch := os.Getenv("ZEROLOOP_DSH_PATCH")
	if !filepath.IsAbs(localPatch) {
		t.Fatal("set ZEROLOOP_DSH_PATCH to an absolute local DSH overlay path")
	}
	patch, err := filepath.EvalSymlinks(localPatch)
	if err != nil {
		t.Fatal(err)
	}
	cfg := deepSeekLiveConfig()
	if cfg.BaseURL == "" {
		t.Fatal("ZEROLOOP_EVAL_BASE_URL is required")
	}
	cfg.APIKeyEnv = "OPENAI_API_KEY"
	model, _, closeModel, err := directModel(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeModel()
	files := map[string]string{"note.txt": "check=ZL-385", "settings.txt": "timeout=15", "expected.txt": "timeout=30"}
	for _, tc := range []struct {
		name, task, want string
		tools            string
	}{
		{"analysis", "只分析，不调用工具。A 用 40 秒，B 用 10 秒。谁更快？只回复 A 或 B。", "B", ""},
		{"read", "仅用 read 读取 note.txt，只回复 check 的值。", "ZL-385", "read"},
		{"compare", "用 read 分别读取 settings.txt 和 expected.txt。只回复 timeout 的当前值和期望值，格式为 当前值->期望值，使用数字。不要修改文件。", "15->30", "read read"},
		{"edit", "在当前目录中先用 read 读取 settings.txt，然后只用 edit 把 timeout=15 改成 timeout=30。再用 read 核验，只回复核验得到的完整配置行。", "timeout=30", "read edit read"},
		{"bash", "仅执行一次 bash 命令 printf ZL_OK，检查退出码。成功时只回复命令输出。", "ZL_OK", "bash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, data := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(data+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			mode := "read-only"
			if tc.name == "edit" {
				mode = "workspace-write"
			}
			cmd := exec.CommandContext(t.Context(), "dsh", "headless", "--patch", patch, "--json", "--permission-mode", mode, "--approval-policy", "never", tc.task)
			cmd.Dir = dir
			cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=" + os.Getenv("PATH"), "DSH_HOME=" + t.TempDir(), "OPENAI_API_KEY=" + key}
			stream, err := cmd.Output()
			if err != nil {
				t.Fatalf("DSH exited: %v", err)
			}
			var dsh, zl []string
			var answer, actual string
			if tc.name == "edit" {
				data, err := os.ReadFile(filepath.Join(dir, "settings.txt"))
				if err != nil || strings.TrimSpace(string(data)) != tc.want {
					t.Error("DSH did not edit the fixture")
				}
			}
			edited := false
			checks := 0
			for _, line := range bytes.Split(bytes.TrimSpace(stream), []byte("\n")) {
				var event struct{ Type, Tool, Text string }
				if json.Unmarshal(line, &event) != nil {
					t.Fatal("invalid DSH output")
				}
				switch event.Type {
				case "tool_call":
					dsh = append(dsh, event.Tool)
				case "final":
					answer = strings.TrimSpace(event.Text)
				}
			}
			in := compactFixture()
			h := in.History.(imageTestHistory)
			h[0].Payload, _ = json.Marshal(tc.task)
			add := func(m protocol.Message) { h = append(h, history.Entry{Seq: h.Through() + 1, Message: m}) }
			for range 6 {
				in.History = h
				out, err := model.Generate(t.Context(), in)
				if err != nil {
					t.Fatal(classifyModelError(err).code)
				}
				in.ModelState = out.ModelState
				for _, m := range out.Messages {
					add(m)
				}
				for _, m := range out.Messages {
					if m.Kind == protocol.AssistantMessage {
						if m.Phase == protocol.FinalAnswer {
							_ = json.Unmarshal(m.Payload, &actual)
						}
						continue
					}
					if m.ToolName != "list_executors" {
						var scope struct {
							Executor string `json:"executor_id"`
						}
						if checks == 0 || json.Unmarshal(m.Payload, &scope) != nil || scope.Executor != "dev" {
							t.Fatal("missing executor check or incorrect target")
						}
					}
					var result any
					switch m.ToolName {
					case "list_executors":
						checks++
						result = map[string]any{"executors": []any{map[string]any{"id": "dev", "online": true, "operations": []string{"shell"}}}}
					case "read_file":
						var q centerprotocol.FileRequest
						if json.Unmarshal(m.Payload, &q) != nil || q.Validate("read_file") != nil || len(q.Ranges) != 1 {
							t.Fatal("invalid read")
						}
						path := strings.TrimPrefix(q.Ranges[0].Path, "./")
						value, ok := files[path]
						if !ok {
							t.Fatal("unknown path")
						}
						if edited && path == "settings.txt" {
							value = "timeout=30"
						}
						zl = append(zl, "read")
						result = map[string]any{"exit_code": 0, "output": fmt.Sprintf("version=%s\n1: %s", strings.Repeat("a", 64), value)}
					case "edit_file":
						var q centerprotocol.FileRequest
						if tc.name != "edit" || json.Unmarshal(m.Payload, &q) != nil || q.Validate("edit_file") != nil || strings.TrimPrefix(q.Path, "./") != "settings.txt" || q.Version != strings.Repeat("a", 64) || len(q.Edits) != 1 || strings.Replace(files["settings.txt"], q.Edits[0].Old, *q.Edits[0].New, 1) != tc.want {
							t.Fatal("wrong edit")
						}
						edited = true
						zl = append(zl, "edit")
						result = map[string]any{"exit_code": 0}
					case "exec_command":
						var q struct{ Shell string }
						if tc.name != "bash" || json.Unmarshal(m.Payload, &q) != nil || q.Shell != "printf ZL_OK" {
							t.Fatal("unexpected command")
						}
						zl = append(zl, "bash")
						result = map[string]any{"exit_code": 0, "output": "ZL_OK"}
					default:
						t.Fatalf("unexpected ZeroLoop tool %q", m.ToolName)
					}
					raw, _ := json.Marshal(result)
					add(protocol.Message{Kind: protocol.ToolResult, CallID: m.CallID, Payload: raw})
				}
				if out.EndsTurn() {
					break
				}
			}
			t.Logf("DSH=%v ZeroLoop=%v executor_checks=%d exact_answer=%t", dsh, zl, checks, answer == tc.want && strings.TrimSpace(actual) == tc.want)
			if answer != tc.want || strings.TrimSpace(actual) != tc.want || !slices.Equal(dsh, strings.Fields(tc.tools)) || !slices.Equal(dsh, zl) {
				t.Error("behavior differs from expected result")
			}
		})
	}
}
