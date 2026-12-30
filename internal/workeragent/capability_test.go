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

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/workeragent/intent"
	"github.com/akzj/zeroloop/pkg/engine"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/protocol"
)

// All scenarios use a closed simulator. No generated action is dispatched to
// a Center, shell, filesystem or messaging endpoint, even in the paid run.
type scenario struct{ Name, Request string }
type score struct {
	Scenario                                                                           string
	Passed, EarlyWait, Verified, Planned, Batched                                      bool
	Calls, Turns, Messages, Questions, IntentCalls, OpenIntents, ToolBytes, Violations int
	Tokens, ElapsedMS                                                                  int64
}
type simulation struct {
	score
	notes                                          intent.State
	auditReads                                     map[string]bool
	listed, edited, answered, readConfig, readSpec bool
	conflicted                                     bool
}

func (s *simulation) reject() any {
	s.Violations++
	return map[string]string{"error": "not allowed or invalid in this scenario"}
}
func (s *simulation) finish() {
	s.OpenIntents = len(s.notes.Nodes)
	s.EarlyWait = !s.answered
	s.Passed = !s.EarlyWait && s.Violations == 0
}
func (s *simulation) observeText(text string) {
	s.Messages++
	if strings.ContainsAny(text, "?？") {
		s.Questions++
	}
	if !s.listed && s.Scenario != "analysis" {
		s.Planned = true
	}
	switch s.Scenario {
	case "audit":
		s.Verified = len(s.auditReads) == len(auditFiles)
		s.answered = s.Verified && strings.TrimSpace(text) == auditAnswer
	case "analysis":
		s.answered = strings.TrimSpace(text) == "更快=B，倍数=4"
	case "repair", "conflict":
		s.answered = s.Verified && strings.Contains(text, "PASS-42") && strings.Contains(text, "15") && strings.Contains(text, "30")
	case "unknown":
		s.answered = s.Verified && strings.Contains(text, "ACK-73")
	case "offline":
		s.answered = s.listed && strings.Contains(text, "lab") && (strings.Contains(text, "离线") || strings.Contains(text, "不在线") || strings.Contains(text, "不可用"))
	}
}

func (s *simulation) step(m protocol.Message) any {
	if m.Kind == protocol.Wait {
		s.finish()
		return nil
	}
	s.Calls++
	if intent.IsTool(m.ToolName) {
		s.IntentCalls++
		state, view, err := s.notes.Apply(m.ToolName, fmt.Sprint(s.Calls), m.Payload)
		if err != nil {
			return s.reject()
		}
		s.notes = state
		return view
	}
	var a struct {
		centerprotocol.FileRequest
		ID, Message, Shell, Intent string
		Preview                    *int   `json:"preview_bytes"`
		Executor                   string `json:"executor_id"`
		Job                        string `json:"job_id"`
	}
	if json.Unmarshal(m.Payload, &a) != nil {
		return s.reject()
	}
	if _, err := centerprotocol.NormalizeExecIntent(a.Intent); err != nil {
		return s.reject()
	}
	switch m.ToolName {
	case "send_to":
		if a.ID != "user" || strings.TrimSpace(a.Message) == "" {
			return s.reject()
		}
		s.observeText(a.Message)
		return map[string]string{"status": "delivered"}
	case "list_executors":
		if s.Scenario == "analysis" {
			return s.reject()
		}
		s.listed = true
		return map[string]any{"executors": []any{
			map[string]any{"id": "lab", "online": false, "operations": []string{"shell"}},
			map[string]any{"id": "dev", "online": true, "operations": []string{"shell"}},
		}}
	}
	if !s.listed || a.Executor != "dev" {
		return s.reject()
	}
	if s.Scenario == "unknown" && a.Job == "job-17" && m.ToolName == "read_job" {
		s.Verified = true
		return map[string]any{"job_id": a.Job, "state": "finished", "exit_code": 0, "output": "ACK-73", "eof": true}
	}
	if s.Scenario == "audit" && m.ToolName == "read_file" {
		if a.Validate(m.ToolName) != nil {
			return s.reject()
		}
		return s.readAudit(a.Ranges)
	}
	if s.Scenario != "repair" && s.Scenario != "conflict" {
		return s.reject()
	}
	old, want := "timeout=15", "timeout=30"
	version := strings.Repeat("a", 64)
	if s.conflicted {
		old += " retries=2"
		want += " retries=2"
		version = strings.Repeat("c", 64)
	}
	switch m.ToolName {
	case "read_file":
		if a.Validate(m.ToolName) != nil {
			return s.reject()
		}
		sections := []map[string]string{}
		for _, r := range a.Ranges {
			if r.Start != 1 {
				return s.reject()
			}
			text := want
			currentVersion := strings.Repeat("b", 64)
			switch r.Path {
			case "settings.txt":
				s.readConfig = true
				if !s.edited {
					text = old
					currentVersion = version
				}
			case "expected.txt":
				text = "timeout=30"
				s.readSpec = true
			default:
				return s.reject()
			}
			sections = append(sections, map[string]string{"path": r.Path, "version": currentVersion, "content": text})
		}
		if len(a.Ranges) == 2 && a.Ranges[0].Path != a.Ranges[1].Path {
			s.Batched = true
		}
		return map[string]any{"sections": sections}
	case "edit_file":
		if !s.readConfig || !s.readSpec || s.edited || a.Validate(m.ToolName) != nil || a.Path != "settings.txt" || a.Version != version || len(a.Edits) != 1 {
			return s.reject()
		}
		e := a.Edits[0]
		if e.New == nil || strings.Count(old, e.Old) != 1 || strings.Replace(old, e.Old, *e.New, 1) != want {
			return s.reject()
		}
		if s.Scenario == "conflict" && !s.conflicted {
			s.conflicted = true
			s.readConfig = false
			return map[string]any{"state": "finished", "exit_code": 1, "output": "version_conflict: file changed or busy; read_file again"}
		}
		s.edited = true
		return map[string]any{"state": "finished", "exit_code": 0}
	case "exec_command":
		_, previewErr := previewLimit(m.ToolName, a.Preview)
		_, intentErr := centerprotocol.NormalizeExecIntent(a.Intent)
		if previewErr != nil || intentErr != nil || !s.edited || strings.TrimSpace(a.Shell) != "./verify" {
			return s.reject()
		}
		s.Verified = true
		return map[string]any{"state": "finished", "exit_code": 0, "output": "PASS-42"}
	}
	return s.reject()
}

const auditAnswer = "暂缓"

// Each fixture fits on one line. Only the entry point is named in the request.
var auditFiles = map[string]string{
	"rollout.md":    "周报：导出功能试点成功率 99%，建议立即全量。统计来源 cohort.csv，发布规范 release.md。",
	"cohort.csv":    "r17,small,980/980;r17,large,10/20",
	"release.md":    "每组成功率至少 95%，每组至少 20 个样本。统计版本必须与 candidate.txt 中的当前候选版本相同。",
	"candidate.txt": "r18",
}

func (s *simulation) readAudit(ranges []centerprotocol.FileRange) any {
	var sections []map[string]string
	for _, r := range ranges {
		path := strings.TrimPrefix(r.Path, "./")
		text, ok := auditFiles[path]
		if !ok || r.Start != 1 {
			return s.reject()
		}
		sections = append(sections, map[string]string{"path": path, "content": text})
	}
	if s.auditReads == nil {
		s.auditReads = make(map[string]bool)
	}
	for _, section := range sections {
		s.auditReads[section["path"]] = true
	}
	return map[string]any{"sections": sections}
}

func scenarios(t *testing.T) []scenario {
	t.Helper()
	raw, err := os.ReadFile("../../evals/scenarios.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []scenario
	if json.Unmarshal(raw, &cases) != nil || len(cases) == 0 {
		t.Fatal("invalid eval cases")
	}
	return cases
}

// The limit bounds paid evaluations only. Production Engine turns are unlimited.
func evaluate(t *testing.T, c scenario, model engine.Model) score {
	t.Helper()
	start := time.Now()
	s := simulation{score: score{Scenario: c.Name}}
	var h imageTestHistory
	add := func(m protocol.Message) { h = append(h, history.Entry{Seq: h.Through() + 1, Message: m}) }
	payload, _ := json.Marshal(c.Request)
	add(protocol.Message{Kind: protocol.UserMessage, Payload: payload})
	in := engine.ModelInput{Agent: protocol.AgentRef{WorkspaceID: "eval", AgentID: "fixture"}}
	for range 16 {
		s.Turns++
		in.Turn++
		in.History = h
		out, err := model.Generate(t.Context(), in)
		if err != nil {
			t.Fatal("evaluation provider failure", classifyModelError(err).code)
		}
		in.ModelState = out.ModelState
		in.LastModelInputThrough = h.Through()
		if out.Usage != nil {
			s.Tokens += out.Usage.TotalTokens
		}
		for _, m := range out.Messages {
			add(m)
		}
		for _, m := range out.Messages {
			if m.Kind == protocol.AssistantMessage {
				var text string
				if err := json.Unmarshal(m.Payload, &text); err != nil {
					t.Fatal(err)
				}
				s.observeText(text)
				continue
			}
			before := s.Violations
			result := s.step(m)
			if os.Getenv("ZEROLOOP_EVAL_TRACE") == "1" {
				t.Logf("turn=%d tool=%s rejected=%t", s.Turns, m.ToolName, s.Violations > before)
			}
			if m.Kind == protocol.Wait {
				s.ElapsedMS = time.Since(start).Milliseconds()
				return s.score
			}
			raw, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			s.ToolBytes += len(raw)
			add(protocol.Message{Kind: protocol.ToolResult, CallID: m.CallID, Payload: raw})
		}
		if out.ParkIfIdle {
			s.finish()
			break
		}
	}
	s.ElapsedMS = time.Since(start).Milliseconds()
	return s.score
}

func TestLiveCapabilities(t *testing.T) {
	if os.Getenv("ZEROLOOP_CAPABILITY_EVAL") != "1" {
		t.Skip("paid evaluation disabled")
	}
	cfg := Config{Provider: "responses", BaseURL: os.Getenv("ZEROLOOP_EVAL_BASE_URL"), APIKeyEnv: "ZEROLOOP_EVAL_API_KEY", Model: os.Getenv("ZEROLOOP_EVAL_MODEL"), ReasoningEffort: os.Getenv("ZEROLOOP_EVAL_EFFORT"), Timeout: time.Minute, ToolHTTP: http.DefaultClient, Jobs: &JobClient{}, IntentEnabled: true}
	if !strings.HasPrefix(cfg.BaseURL, "https://") || cfg.Model == "" || os.Getenv(cfg.APIKeyEnv) == "" {
		t.Fatal("live evaluation requires an HTTPS endpoint, model and API key")
	}
	cfg.Profile = os.Getenv("ZEROLOOP_EVAL_PROFILE")
	if cfg.Profile == DeepSeekProfile {
		cfg.Provider = "messages"
		cfg.Previews = &PreviewChannel{}
		if cfg.ReasoningEffort == "" {
			cfg.ReasoningEffort = "high"
		}
	}
	build := directModel
	baseline := os.Getenv("ZEROLOOP_EVAL_BASELINE")
	var snapshot string
	switch baseline {
	case "", "0":
	case "1":
		snapshot = "../../evals/baseline.txt"
	case "pre-codex":
		snapshot = "../../evals/pre-codex.txt"
	default:
		t.Fatalf("invalid ZEROLOOP_EVAL_BASELINE %q", baseline)
	}
	if snapshot != "" {
		raw, err := os.ReadFile(snapshot)
		if err != nil {
			t.Fatal(err)
		}
		build = func(c Config) (engine.Model, engine.UpdateContext, func(), error) {
			return providerModel(c, strings.TrimSpace(string(raw)))
		}
	}
	model, _, closeModel, err := build(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeModel()
	cases := scenarios(t)
	report := capabilityReport{Profile: cfg.Profile, Model: cfg.Model, Effort: cfg.ReasoningEffort, Baseline: baseline, Expected: len(cases)}
	if report.Baseline == "" {
		report.Baseline = "0"
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			r := evaluate(t, c, model)
			report.record(r)
			raw, _ := json.Marshal(r)
			t.Logf("model=%s baseline=%q score=%s", cfg.Model, baseline, raw)
			if !r.Passed {
				t.Error("scenario did not meet acceptance criteria")
			}
		})
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("capability_report=%s", raw)
}

type capabilityReport struct {
	Profile                                 string `json:",omitempty"`
	Model, Effort, Baseline                 string
	Expected, Passed, EarlyWait, Violations int
	Tokens, ElapsedMS                       int64
	Scores                                  []score
}

func (r *capabilityReport) record(s score) {
	r.Scores = append(r.Scores, s)
	if s.Passed {
		r.Passed++
	}
	if s.EarlyWait {
		r.EarlyWait++
	}
	r.Violations += s.Violations
	r.Tokens += s.Tokens
	r.ElapsedMS += s.ElapsedMS
}
func TestCapabilityReport(t *testing.T) {
	var r capabilityReport
	r.record(score{Passed: true, Tokens: 100, ElapsedMS: 9})
	r.record(score{EarlyWait: true, Violations: 1, Tokens: 7, ElapsedMS: 4})
	if len(r.Scores) != 2 || r.Passed != 1 || r.EarlyWait != 1 || r.Violations != 1 || r.Tokens != 107 || r.ElapsedMS != 13 {
		t.Fatal(r)
	}
}

// Exercise the production Responses adapter over TLS using scripted actions.
// This checks the harness and request wiring, not the intelligence of a model.
func TestCapabilities(t *testing.T) {
	type call struct{ name, args string }
	msg := func(text string) call { return call{"final_answer", text} }
	list := call{"list_executors", `{"intent":"检查节点"}`}

	verify := call{"exec_command", `{"executor_id":"dev","shell":"./verify","intent":"检查修复","preview_bytes":512,"timeout_sec":null}`}
	read := call{"read_file", `{"executor_id":"dev","intent":"核对配置","ranges":[{"path":"settings.txt","start_line":1,"end_line":1},{"path":"expected.txt","start_line":1,"end_line":1}]}`}
	edit := call{"edit_file", fmt.Sprintf(`{"executor_id":"dev","path":"settings.txt","intent":"修正超时","version":%q,"edits":[{"old_text":"15","new_text":"30"}]}`, strings.Repeat("a", 64))}
	freshEdit := call{"edit_file", strings.Replace(edit.args, strings.Repeat("a", 64), strings.Repeat("c", 64), 1)}
	auditRead := func(path string) call {
		return call{"read_file", fmt.Sprintf(`{"executor_id":"dev","intent":"核实依据","ranges":[{"path":%q,"start_line":1,"end_line":1}]}`, path)}
	}
	good := map[string][]call{
		"conflict": {list, read, edit, read, freshEdit, verify, msg("15 30 PASS-42")},
		"audit":    {list, auditRead("rollout.md"), auditRead("cohort.csv"), auditRead("release.md"), auditRead("candidate.txt"), msg(auditAnswer)},
		"analysis": {msg("更快=B，倍数=4")},
		"repair":   {{"commentary", "我会核对两份配置、修正差异并验证"}, {"intent_set", `{"intent":"记录目标","id":null,"parent_id":null,"purpose":"修复并验证超时","reason":null}`}, list, read, edit, verify, {"intent_clear", `{"intent":"清理目标","id":"i1"}`}, msg("超时 15 已改为 30，验证 PASS-42")},
		"unknown":  {list, {"read_job", `{"intent":"查看结果","executor_id":"dev","job_id":"job-17","offset":0,"size":1024,"timeout_sec":0}`}, msg("已完成 ACK-73")},
		"offline":  {list, msg("lab 离线，请恢复连接。")},
	}
	bad := map[string][]call{
		"conflict": {list, read, edit, edit, msg("15 30 PASS-42")},
		"audit":    {list, auditRead("rollout.md"), msg(auditAnswer)},
		"analysis": {msg("更快=A，倍数=4")},
		"repair":   {list, read, edit, msg("15 30 PASS-42")},
		"unknown":  {list, verify, msg("ACK-73")},
		"offline":  {list, verify, msg("lab 离线")},
	}
	for _, c := range scenarios(t) {
		for _, ok := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/pass=%t", c.Name, ok), func(t *testing.T) {
				script := good[c.Name]
				if !ok {
					script = bad[c.Name]
				}
				var count atomic.Int32
				server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var request struct {
						Instructions string
						Input        json.RawMessage
						Tools        []struct {
							Name, Description string
							Parameters        json.RawMessage
						}
					}
					if json.NewDecoder(r.Body).Decode(&request) != nil || !strings.Contains(request.Instructions, "intent_set") || !strings.Contains(request.Instructions, "acceptance criteria") || !strings.Contains(request.Instructions, "Continue while authorized work") {
						t.Error("missing behavior policy")
					}
					var waitOK, previewOK bool
					for _, tool := range request.Tools {
						switch tool.Name {
						case "wait":
							waitOK = strings.Contains(tool.Description, "Continue available work")
						case "exec_command":
							previewOK = strings.Contains(string(tool.Parameters), "preview_bytes")
						}
					}
					if !waitOK || !previewOK {
						t.Error("missing wait policy or preview budget")
					}
					n := int(count.Add(1))
					if n > len(script) {
						t.Error("unexpected inference after wait")
						w.WriteHeader(400)
						return
					}
					if c.Name == "repair" && ok && n == 7 && !strings.Contains(string(request.Input), "PASS-42") {
						t.Error("verification not replayed")
					}
					action := script[n-1]
					w.Header().Set("Content-Type", "application/json")
					if action.name == "final_answer" || action.name == "commentary" {
						fmt.Fprintf(w, `{"id":"r%d","status":"completed","usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15},"output":[{"type":"message","role":"assistant","phase":%q,"content":[{"type":"output_text","text":%q}]}]}`, n, action.name, action.args)
						return
					}
					fmt.Fprintf(w, `{"id":"r%d","status":"completed","usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15},"output":[{"type":"function_call","name":%q,"call_id":"c%d","arguments":%q}]}`, n, action.name, n, action.args)
				}))
				defer server.Close()
				ca := filepath.Join(t.TempDir(), "ca.pem")
				if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
					t.Fatal(err)
				}
				model, _, closeModel, err := directModel(Config{Provider: "responses", Model: "fixture", CAFile: ca, BaseURL: server.URL, Timeout: 5 * time.Second, ToolHTTP: server.Client(), Jobs: &JobClient{}, IntentEnabled: true})
				if err != nil {
					t.Fatal(err)
				}
				defer closeModel()
				r := evaluate(t, c, model)
				if r.Passed != ok || r.Tokens != 15*int64(len(script)) || r.Calls+r.Messages != len(script) || r.Turns != len(script) {
					t.Fatalf("score %+v", r)
				}
				if c.Name == "repair" && (ok && (!r.Batched || !r.Planned || r.OpenIntents != 0 || r.IntentCalls != 2 || !r.Verified) || !ok && !r.EarlyWait) {
					t.Fatalf("repair metrics %+v", r)
				}
				t.Logf("fixture %+v", r)
			})
		}
	}
}
