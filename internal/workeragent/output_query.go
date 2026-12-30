package workeragent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/pkg/engine"
)

func queryToolDefinition(schema func(map[string]any) map[string]any) toolDefinition {
	text := map[string]string{"type": "string"}
	opt := func(kind, desc string) any {
		return map[string]any{"type": []string{kind, "null"}, "description": desc}
	}
	return toolDefinition{centerprotocol.ToolQueryJobOutput, `Query available job output without running commands. follow: wait for new matching complete lines while running; reuse next_cursor even on no matches. When stop_waiting is true, only drain remaining pages with timeout_sec=0 if next_cursor is present. tail: last N lines (newest page first). search: matching lines with merged context and source offsets. count: matching lines, not occurrences. group: frequency by first match per line, descending. Null pattern matches all lines. Results cover only stored bytes; check coverage. For non-follow pages reuse identical arguments with next_cursor; restart on changed snapshot.`, schema(map[string]any{
		"executor_id": text, "job_id": text, "mode": map[string]any{"type": "string", "enum": []string{"tail", "search", "count", "group", "follow"}},
		"timeout_sec": opt("integer", "Follow only: wait 0-5 seconds, default 5. Null otherwise."),
		"offset":      opt("integer", "Follow only: initial read_job byte offset, default 0. Includes the containing line. Null with cursor."),
		"pattern":     opt("string", "Literal by default, or Go regular expression. Null for tail or all lines."), "regex": opt("boolean", "True for Go regex, e.g. ^FAIL +([^ ]+). Default false."),
		"before": opt("integer", "Search context lines before, 0-20."), "after": opt("integer", "Search context lines after, 0-20."),
		"capture": opt("integer", "Group only: null groups identical lines; 0 groups whole match, 1 first captured field, etc."),
		"limit":   opt("integer", "Rows per page or tail length, 1-200, default 40. Null for count."), "cursor": opt("string", "Null on first request; otherwise next_cursor."),
	})}
}

type outputQuery struct {
	ExecutorID string `json:"executor_id"`
	JobID      string `json:"job_id"`
	Mode       string `json:"mode"`
	Pattern    string `json:"pattern"`
	Regex      bool   `json:"regex"`
	Before     int    `json:"before"`
	After      int    `json:"after"`
	Capture    *int   `json:"capture"`
	Limit      *int   `json:"limit"`
	Cursor     string `json:"cursor"`
	Offset     *int   `json:"offset"`
	Timeout    *int   `json:"timeout_sec"`
}

func (q outputQuery) compile() (*regexp.Regexp, error) {
	if !idPattern.MatchString(q.JobID) || !idPattern.MatchString(q.ExecutorID) {
		return nil, errToolInput
	}
	switch {
	case q.Mode != "follow" && (q.Offset != nil || q.Timeout != nil):
		return nil, fmt.Errorf("%w: set offset and timeout_sec to null outside follow mode", errToolInput)
	case q.Timeout != nil && (*q.Timeout < 0 || *q.Timeout > 5):
		return nil, fmt.Errorf("%w: follow timeout_sec must be 0–5 seconds", errToolInput)
	case q.Offset != nil && q.Cursor != "":
		return nil, fmt.Errorf("%w: set offset to null when continuing with cursor", errToolInput)
	case q.Offset != nil && (*q.Offset < 0 || *q.Offset > centerprotocol.MaxJobOutput):
		return nil, fmt.Errorf("%w: follow offset must be 0–%d bytes", errToolInput, centerprotocol.MaxJobOutput)
	}
	if q.Mode != "follow" && q.Mode != "search" && q.Mode != "tail" && q.Mode != "group" && q.Mode != "count" {
		return nil, fmt.Errorf("%w: unknown query mode", errToolInput)
	}
	if q.Limit != nil && (*q.Limit < 1 || *q.Limit > 200) || q.Before < 0 || q.Before > 20 || q.After < 0 || q.After > 20 || len(q.Pattern) > 512 || len(q.Cursor) > 96 {
		return nil, fmt.Errorf("%w: limit 1-200, context 0-20, pattern up to 512 bytes", errToolInput)
	}
	if q.Mode != "search" && (q.Before != 0 || q.After != 0) || q.Mode == "tail" && (q.Pattern != "" || q.Regex) || q.Mode == "count" && (q.Limit != nil || q.Cursor != "") {
		return nil, fmt.Errorf("%w: incompatible query options", errToolInput)
	}
	expr := q.Pattern
	if !q.Regex {
		expr = regexp.QuoteMeta(expr)
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid Go regex: %v", errToolInput, err)
	}
	if q.Capture != nil && (q.Mode != "group" || *q.Capture < 0 || *q.Capture > re.NumSubexp()) {
		return nil, fmt.Errorf("%w: invalid group capture", errToolInput)
	}
	return re, nil
}
func (t agentTools) queryJobOutput(ctx context.Context, ref engine.AgentRef, d engine.Delivery) (any, error) {
	var args struct {
		outputQuery
		Intent string `json:"intent"`
	}
	dec := json.NewDecoder(bytes.NewReader(d.Message.Payload))
	dec.DisallowUnknownFields()
	if dec.Decode(&args) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, errToolInput
	}
	if _, err := centerprotocol.NormalizeExecIntent(args.Intent); err != nil {
		return nil, fmt.Errorf("%w: %s", errToolInput, err)
	}
	re, err := args.compile()
	if err != nil {
		return nil, err
	}
	req := toolRequest{ChatRef: centerprotocol.ChatRef{WorkspaceID: string(ref.WorkspaceID), AgentID: string(ref.AgentID)}, JobID: args.JobID, ExecutorID: args.ExecutorID, DeliveryID: d.ID}
	if args.Mode == "follow" {
		return t.followOutput(ctx, d.SourceEventID, req, args.outputQuery, re)
	}
	view, err := t.loadJobOutput(ctx, d.SourceEventID, req, 0, func(*jobOutputView) (bool, error) { return true, nil })
	if err != nil {
		return nil, err
	}
	return args.evaluate(view, re)
}

type queryLine struct {
	Line    int    `json:"line"`
	Offset  int    `json:"offset"`
	Text    string `json:"text"`
	Match   bool   `json:"match,omitempty"`
	Clipped bool   `json:"clipped,omitempty"`
}
type queryGroup struct {
	Value   string `json:"value"`
	Count   int    `json:"count"`
	Clipped bool   `json:"clipped,omitempty"`
}
type queryResult struct {
	outputInfo
	TotalLines       int          `json:"total_lines"`
	MatchingLines    int          `json:"matching_lines"`
	TotalGroups      int          `json:"total_groups,omitempty"`
	UnmatchedCapture int          `json:"unmatched_capture,omitempty"`
	Lines            []queryLine  `json:"lines,omitempty"`
	Groups           []queryGroup `json:"groups,omitempty"`
	NextCursor       string       `json:"next_cursor,omitempty"`
}

// Bind pagination to the exact stored bytes, query and job state. This is a
// consistency check, not authorization: every page reuses the normal read path.
func (q outputQuery) pageStart(v *jobOutputView) (int, string, error) {
	cursor := q.Cursor
	q.Cursor = ""
	h := sha256.New()
	enc := json.NewEncoder(h)
	_ = enc.Encode(q)
	_ = enc.Encode(v.info())
	h.Write(v.data)
	prefix := fmt.Sprintf("%x:", h.Sum(nil)[:16])
	if cursor == "" {
		return 0, prefix, nil
	}
	n, err := strconv.Atoi(strings.TrimPrefix(cursor, prefix))
	if !strings.HasPrefix(cursor, prefix) || err != nil || n < 1 || n > len(v.data) {
		return 0, "", fmt.Errorf("%w: output or query changed; restart with null cursor", errToolInput)
	}
	return n, prefix, nil
}

const queryPageBytes = 12 << 10

func (q outputQuery) evaluate(v *jobOutputView, re *regexp.Regexp) (queryResult, error) {
	r := queryResult{outputInfo: v.info()}
	start, prefix, err := q.pageStart(v)
	if err != nil {
		return r, err
	}
	limit := 40
	if q.Limit != nil {
		limit = *q.Limit
	}
	data := v.data
	if len(data) == 0 {
		return r, nil
	}
	lines := bytes.Split(bytes.TrimSuffix(data, []byte{'\n'}), []byte{'\n'})
	r.TotalLines = len(lines)
	budget := queryPageBytes
	// Budget the JSON representation, including escaping of control characters.
	fits := func(row any) bool { raw, _ := json.Marshal(row); budget -= len(raw) + 1; return budget >= 0 }
	// A bounded tail page must contain the newest line, even for very long rows.
	if q.Mode == "tail" {
		r.MatchingLines = min(len(lines), limit)
		end := len(bytes.TrimSuffix(data, []byte{'\n'}))
		for n := 0; n < r.MatchingLines; n++ {
			i := len(lines) - 1 - n
			base := end - len(lines[i])
			end = base - 1
			if n < start {
				continue
			}
			text, delta, clipped := queryExcerpt(bytes.TrimSuffix(lines[i], []byte{'\r'}), 0, true)
			row := queryLine{Line: i + 1, Offset: base + delta, Text: text, Clipped: clipped}
			if !fits(row) {
				r.NextCursor = prefix + strconv.Itoa(n)
				break
			}
			r.Lines = append(r.Lines, row)
		}
		slices.Reverse(r.Lines)
		return r, nil
	}
	// Difference array merges overlapping context windows without duplicate lines.
	windows := make([]int, len(lines)+1)
	matches := make([]int, len(lines))
	counts := map[string]int{}
	for i, line := range lines {

		line = bytes.TrimSuffix(line, []byte{'\r'})
		loc := re.FindSubmatchIndex(line)
		if loc == nil {
			continue
		}
		r.MatchingLines++
		switch q.Mode {
		case "count":
			continue
		case "group":
			if q.Capture != nil {
				k := *q.Capture * 2
				if loc[k] < 0 {
					r.UnmatchedCapture++
					continue
				}
				line = line[loc[k]:loc[k+1]]
			}
			counts[string(line)]++
		default:
			matches[i] = loc[0] + 1
			windows[max(0, i-q.Before)]++
			windows[min(len(lines), i+q.After+1)]--
		}
	}
	if q.Mode == "count" {
		return r, nil
	}
	if q.Mode == "group" {
		groups := make([]queryGroup, 0, len(counts))
		for key, n := range counts {
			groups = append(groups, queryGroup{Value: key, Count: n})
		}
		sort.Slice(groups, func(i, j int) bool {
			a, b := groups[i], groups[j]
			if a.Count == b.Count {
				return a.Value < b.Value
			}
			return a.Count > b.Count
		})
		r.TotalGroups = len(groups)
		for i := start; i < len(groups); i++ {
			g := groups[i]
			g.Value, _, g.Clipped = queryExcerpt([]byte(g.Value), 0, false)
			if len(r.Groups) >= limit || !fits(g) {
				r.NextCursor = prefix + strconv.Itoa(i)
				break
			}
			r.Groups = append(r.Groups, g)
		}
		return r, nil
	}
	offset, active := 0, 0
	for i, line := range lines {
		base := offset
		offset += len(line) + 1
		active += windows[i]
		if i < start || active == 0 {
			continue
		}
		line = bytes.TrimSuffix(line, []byte{'\r'})
		text, delta, clipped := queryExcerpt(line, max(0, matches[i]-1), false)
		row := queryLine{Line: i + 1, Offset: base + delta, Text: text, Match: q.Mode == "search" && matches[i] != 0, Clipped: clipped}
		if len(r.Lines) >= limit || !fits(row) {
			r.NextCursor = prefix + strconv.Itoa(i)
			break
		}
		r.Lines = append(r.Lines, row)
	}
	return r, nil
}

// For huge lines show the hit (or the end for tail), not an unrelated prefix.
func queryExcerpt(line []byte, hit int, tail bool) (string, int, bool) {
	const width = 1536
	start := min(max(0, hit-width/3), max(0, len(line)-width))
	if tail {
		start = max(0, len(line)-width)
	}
	if start > 0 {
		for n := 0; n < 3 && start < len(line) && !utf8.RuneStart(line[start]); n++ {
			start++
		}
	}
	text, end := outputPage(line, start, width, true)
	return text, start, start > 0 || end < len(line)
}
