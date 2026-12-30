package workeragent

import (
	"encoding/json"
	"sort"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/protocol"
)

// DSH surface, ZeroLoop dispatch. Do not advertise local-only capabilities
// (workdir overrides, permission escalation, unrestricted writes).
func dsTools(c Config) []dsTool {
	tools := []dsTool{}
	add := func(name, desc string, fields map[string]string, required ...string) {
		properties := map[string]any{}
		for k, typ := range fields {
			properties[k] = map[string]string{"type": typ}
		}
		schema := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
		if len(required) > 0 {
			schema["required"] = required
		}
		tools = append(tools, dsTool{name, desc, schema})
	}
	add("wait", "Suspend for an external event or an explicit pause. A normal answer ends the turn automatically.", nil)
	for _, t := range agentToolDefinitions(c) {
		switch t.name {
		case "read_file":
			add("read", "Read a UTF-8 file with line numbers and a version. offset is a 1-based line (default 1); limit is 1–500 lines (default 200).", map[string]string{"executor_id": "string", "file_path": "string", "offset": "integer", "limit": "integer"}, "executor_id", "file_path")
		case "edit_file":
			add("edit", "Replace a unique literal in an existing UTF-8 file. Copy version from the latest read. Empty new_string deletes. Read again on conflict.", map[string]string{"executor_id": "string", "file_path": "string", "version": "string", "old_string": "string", "new_string": "string"}, "executor_id", "file_path", "version", "old_string", "new_string")
		case "exec_command":
			add("bash", "Run one Bash command on the selected online Executor. For file inspection use read. Give a short description in the user's language. Check exit code. Use yieldMs=0 to launch in background, otherwise wait up to yieldMs (default 2000, max 15000). Completion sends job_finished. Optional timeoutMs is 1–7200000.", map[string]string{"executor_id": "string", "description": "string", "command": "string", "timeoutMs": "integer", "yieldMs": "integer"}, "executor_id", "description", "command")
		case "read_job":
			add("job_output", "Read a known job by ID after checking access. offset starts at byte 0. Continue with next_offset until eof. Set wait only when blocked.", map[string]string{"executor_id": "string", "job_id": "string", "offset": "integer", "wait": "boolean"}, "executor_id", "job_id")
		case "send_to":
			add("send_message", "Send a message to another authorized agent. Reply directly to the user with normal text.", map[string]string{"agent": "string", "message": "string"}, "agent", "message")
		case "jobs":
			add("job_list", "List jobs on one Executor. Continue using next_cursor.", map[string]string{"executor_id": "string", "cursor": "string"}, "executor_id")
		case "cancel_job":
			add("job_kill", "Request cancellation of an authorized job.", map[string]string{"executor_id": "string", "job_id": "string"}, "executor_id", "job_id")
		default:
			tools = append(tools, dsTool{t.name, t.description, t.schema})
		}
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	return tools
}
func dsToolInput(name string, raw json.RawMessage) (string, json.RawMessage, error) {
	var a map[string]json.RawMessage
	if json.Unmarshal(raw, &a) != nil || a == nil {
		return "", nil, protocol.ErrModelProtocol
	}
	move := func(from, to string) {
		if value, ok := a[from]; ok {
			a[to] = value
			delete(a, from)
		}
	}
	switch name {
	case "bash":
		name = centerprotocol.ToolExecCommand
		move("command", "shell")
		move("yieldMs", "yield_ms")
		move("description", "intent")
		if v, ok := a["timeoutMs"]; ok {
			var ms int64
			if json.Unmarshal(v, &ms) != nil || ms < 1 || ms > 7200000 {
				return "", nil, protocol.ErrModelProtocol
			}
			a["timeout_sec"], _ = json.Marshal((ms + 999) / 1000)
			delete(a, "timeoutMs")
		}
	case "read":
		name = centerprotocol.ToolReadFile
		start, limit := 1, 200
		if a["offset"] != nil && json.Unmarshal(a["offset"], &start) != nil || a["limit"] != nil && json.Unmarshal(a["limit"], &limit) != nil || start < 1 || limit < 1 || limit > 500 {
			return "", nil, protocol.ErrModelProtocol
		}
		a["ranges"], _ = json.Marshal([]any{map[string]any{"path": a["file_path"], "start_line": start, "end_line": start + limit - 1}})
		delete(a, "file_path")
		delete(a, "offset")
		delete(a, "limit")
		a["intent"] = json.RawMessage(`"Read file"`)
	case "edit":
		name = centerprotocol.ToolEditFile
		move("file_path", "path")
		a["edits"], _ = json.Marshal([]any{map[string]any{"old_text": a["old_string"], "new_text": a["new_string"]}})
		delete(a, "old_string")
		delete(a, "new_string")
		a["intent"] = json.RawMessage(`"Edit file"`)
	case "job_output":
		name = centerprotocol.ToolReadJob
		a["size"] = json.RawMessage("8192")
		a["timeout_sec"] = json.RawMessage("0")
		if string(a["wait"]) == "true" {
			a["timeout_sec"] = json.RawMessage("5")
		}
		delete(a, "wait")
	case "job_kill":
		name = centerprotocol.ToolCancelJob
	case "job_list":
		name = centerprotocol.ToolJobs
	case "send_message":
		name = centerprotocol.ToolSendTo
		move("agent", "id")
	default:
		return name, raw, nil
	}
	payload, err := json.Marshal(a)
	return name, payload, err
}
