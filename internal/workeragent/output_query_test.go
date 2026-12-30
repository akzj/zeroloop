package workeragent

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/pkg/engine"
)

func runOutputQuery(t *testing.T, body, text string) queryResult {
	t.Helper()
	var q outputQuery
	if err := json.Unmarshal([]byte(body), &q); err != nil {
		t.Fatal(err)
	}
	q.JobID = "job"
	q.ExecutorID = "node-a"
	re, err := q.compile()
	if err != nil {
		t.Fatal(err)
	}
	r, err := q.evaluate(&jobOutputView{data: []byte(text), kind: "final", terminal: true}, re)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestOutputSearchContextAndCount(t *testing.T) {
	text := "跳过\r\n前\r\nFAIL a\n中\nFAIL b\n尾\n"
	r := runOutputQuery(t, `{"mode":"search","pattern":"^FAIL","regex":true,"before":1,"after":1}`, text)
	if r.TotalLines != 6 || r.MatchingLines != 2 || len(r.Lines) != 5 || r.Lines[0].Line != 2 || r.Lines[0].Text != "前" || r.Lines[1].Offset != strings.Index(text, "FAIL") || !r.Lines[1].Match || r.Lines[2].Match {
		t.Fatalf("bad context: %+v", r)
	}
	r = runOutputQuery(t, `{"mode":"count","pattern":"a.b"}`, "a.b a.b\naxb\na.b")
	if r.MatchingLines != 2 || len(r.Lines) != 0 {
		t.Fatal(r)
	}
	r = runOutputQuery(t, `{"mode":"tail","limit":2}`, text)
	if len(r.Lines) != 2 || r.Lines[1].Text != "尾" {
		t.Fatal(r)
	}
	r = runOutputQuery(t, `{"mode":"count"}`, "")
	if r.TotalLines != 0 || r.MatchingLines != 0 {
		t.Fatal(r)
	}
}

func TestOutputGroupsAndCursor(t *testing.T) {
	text := "FAIL z\nFAIL a\nFAIL z\nFAIL b\npass\n"
	limit, cap := 2, 1
	q := outputQuery{JobID: "job", ExecutorID: "node-a", Mode: "group", Pattern: `^FAIL (\w+)`, Regex: true, Capture: &cap, Limit: &limit}
	re, err := q.compile()
	if err != nil {
		t.Fatal(err)
	}
	v := &jobOutputView{data: []byte(text), kind: "snapshot"}
	r, err := q.evaluate(v, re)
	if err != nil || r.TotalGroups != 3 || r.MatchingLines != 4 || len(r.Groups) != 2 || r.Groups[0].Value != "z" || r.Groups[0].Count != 2 || r.Groups[1].Value != "a" || r.NextCursor == "" {
		t.Fatalf("%+v %v", r, err)
	}
	q.Cursor = r.NextCursor
	r, err = q.evaluate(v, re)
	if err != nil || len(r.Groups) != 1 || r.Groups[0].Value != "b" || r.NextCursor != "" {
		t.Fatalf("%+v %v", r, err)
	}
	v.data[0] = 'x'
	if _, err = q.evaluate(v, re); !errors.Is(err, errToolInput) {
		t.Fatal("stale cursor accepted")
	}
}

func TestOutputQueryBounds(t *testing.T) {
	text := strings.Repeat("文", 4000) + "needle" + strings.Repeat("字", 4000)
	r := runOutputQuery(t, `{"mode":"search","pattern":"needle"}`, text)
	if len(r.Lines) != 1 || !r.Lines[0].Clipped || !strings.Contains(r.Lines[0].Text, "needle") || strings.Contains(r.Lines[0].Text, "�") {
		t.Fatal("bad match excerpt")
	}
	r = runOutputQuery(t, `{"mode":"search"}`, strings.Repeat(strings.Repeat("\u0000", 1600)+"\n", 20))
	raw, _ := json.Marshal(r)
	if len(raw) > queryPageBytes+1024 || len(r.Lines) == 0 || r.NextCursor == "" {
		t.Fatalf("budget %d", len(raw))
	}
	r = runOutputQuery(t, `{"mode":"count","pattern":"missing"}`, strings.Repeat("a", centerprotocol.MaxJobOutput))
	if r.Coverage != "at_capture_limit_possibly_truncated" || r.MatchingLines != 0 {
		t.Fatal(r)
	}
	for _, body := range []string{`{"mode":"search","regex":true,"pattern":"("}`, `{"mode":"group","capture":1}`, `{"mode":"tail","before":1}`, `{"mode":"count","limit":10}`, `{"mode":"search","limit":-1}`} {
		var q outputQuery
		json.Unmarshal([]byte(body), &q)
		q.JobID = "job"
		q.ExecutorID = "node-a"
		if _, err := q.compile(); !errors.Is(err, errToolInput) {
			t.Fatalf("accepted %s", body)
		}
	}
}

func TestOutputPreview(t *testing.T) {
	for _, n := range []int{0, 4096, previewBytes} {
		v := jobOutputView{terminal: true, data: []byte(strings.Repeat("x", n))}
		p := v.page(0, previewBytes, true)
		if !p.EOF || p.NextOffset != n || len(p.Output) != n || p.Tail != "" {
			t.Fatalf("short length %d", n)
		}
	}
	text := strings.Repeat("a", 2047) + strings.Repeat("🙂", 3000) + "END"
	v := jobOutputView{terminal: true, data: []byte(text)}
	p := v.page(0, previewBytes, true)
	if p.EOF || p.NextOffset >= p.TailOffset || text[:p.NextOffset] != p.Output || text[p.TailOffset:] != p.Tail || !strings.HasSuffix(p.Tail, "END") || !utf8.ValidString(p.Tail) {
		t.Fatal("bad head/tail")
	}
	v.terminal = false
	p = v.page(0, previewBytes, true)
	if p.Tail != "" || p.EOF || p.NextOffset < previewBytes-3 {
		t.Fatal("live preview should be sequential")
	}
}

func TestQueryToolUsesScopedReadOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q toolRequest
		if r.URL.Path != "/v1/agent-tools/read_job" || r.Header.Get("X-Zeroloop-Source-Event") != "source" || json.NewDecoder(r.Body).Decode(&q) != nil || q.JobID != "job" || q.WorkspaceID != "ws" || q.AgentID != "agent" || q.ExecutorID != "node-a" || q.WaitMS != 0 {
			t.Error("incorrect scoped read")
			w.WriteHeader(400)
			return
		}
		json.NewEncoder(w).Encode(centerprotocol.JobRead{Job: centerprotocol.Job{Spec: centerprotocol.JobSpec{ID: "job", ExecutorID: "node-a"}, State: centerprotocol.Finished, Result: centerprotocol.Result{LogsRef: "final"}}})
	}))
	defer srv.Close()
	tool := agentTools{jobs: &JobClient{KeyService: finalOutputFixture{data: []byte("test\nFAIL something")}}, control: &toolClient{base: srv.URL, http: srv.Client()}}
	d := engine.Delivery{ID: "d", SourceEventID: "source", Message: engine.Message{ToolName: centerprotocol.ToolQueryJobOutput, Payload: []byte(`{"intent":"Search logs","job_id":"job","executor_id":"node-a","mode":"search","pattern":"FAIL","regex":null,"capture":null,"before":null,"after":null,"limit":null,"cursor":null}`)}}
	got, err := tool.runTool(t.Context(), engine.AgentRef{WorkspaceID: "ws", AgentID: "agent"}, d)
	if err != nil {
		t.Fatal(err)
	}
	result := got.(queryResult)
	if len(result.Lines) != 1 || result.Lines[0].Line != 2 || result.Source != "final" {
		t.Fatal(result)
	}
}

func TestTailStartsWithNewestPage(t *testing.T) {
	text := strings.Repeat(strings.Repeat("a", 1500)+"\n", 20) + "latest\n"
	r := runOutputQuery(t, `{"mode":"tail","limit":20}`, text)
	if r.NextCursor == "" || len(r.Lines) == 0 {
		t.Fatal("expected paged tail")
	}
	last := r.Lines[len(r.Lines)-1]
	if last.Text != "latest" || last.Offset != strings.Index(text, "latest") {
		t.Fatal(last)
	}
}

func TestCommandContextBudget(t *testing.T) {
	data := []byte(strings.Repeat("操作完成\n", 2000))
	view := jobOutputView{data: data, terminal: true, kind: "final"}
	for _, n := range []int{0, 256, 4096, 8192} {
		var request *int
		if n != 0 {
			request = &n
		}
		size, err := previewLimit(centerprotocol.ToolExecCommand, request)
		if err != nil || n == 0 && size != 4096 || n != 0 && size != n {
			t.Fatalf("preview %d %v", size, err)
		}
		p := view.page(0, size, true)
		if p.EOF || len(p.Output)+len(p.Tail) > size || p.OmittedBytes != p.TailOffset-p.NextOffset || p.OmittedBytes < 1 {
			t.Fatalf("invalid gap for %d", size)
		}
		var rebuilt strings.Builder
		rebuilt.WriteString(p.Output)
		for offset := p.NextOffset; offset < p.TailOffset; {
			page := view.page(offset, min(8192, p.TailOffset-offset), false)
			if page.OmittedBytes != 0 || page.NextOffset <= offset {
				t.Fatal("invalid explicit page")
			}
			rebuilt.WriteString(page.Output)
			offset = page.NextOffset
		}
		rebuilt.WriteString(p.Tail)
		if rebuilt.String() != string(data) {
			t.Fatal("preview lost bytes")
		}
	}
	for _, n := range []int{-1, 0, 255, 8193} {
		if _, err := previewLimit(centerprotocol.ToolExecCommand, &n); err == nil {
			t.Fatal("invalid limit")
		}
		var delivery engine.Delivery
		delivery.Message.ToolName = centerprotocol.ToolExecCommand
		delivery.Message.Payload = json.RawMessage(fmt.Sprintf(`{"executor_id":"dev","shell":"true","intent":"test","preview_bytes":%d}`, n))
		tool := agentTools{control: &toolClient{}, jobs: &JobClient{}}
		if _, err := tool.runTool(t.Context(), engine.AgentRef{}, delivery); !errors.Is(err, errToolInput) {
			t.Fatalf("invalid budget reached submission: %v", err)
		}
	}
	if size, err := previewLimit(centerprotocol.ToolReadFile, nil); size != 8192 || err != nil {
		t.Fatal("file budget changed")
	}
}
