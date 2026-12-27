package workeragent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
)

type followResult struct {
	outputInfo
	Lines       []queryLine `json:"lines"`
	NextOffset  int         `json:"next_offset"`
	NextCursor  string      `json:"next_cursor,omitempty"`
	EOF         bool        `json:"eof"`
	StopWaiting bool        `json:"stop_waiting"`
}

// Only consumed bytes participate: appending to a snapshot keeps the cursor
// valid. A replacement final output must never silently skip different bytes.
func (q outputQuery) followCursor(prefix []byte) string {
	h := sha256.New()
	_ = json.NewEncoder(h).Encode([]any{q.JobID, q.ExecutorID, q.Pattern, q.Regex})
	h.Write(prefix)
	return fmt.Sprintf("%d:%x", len(prefix), h.Sum(nil)[:16])
}

func (t agentTools) followOutput(ctx context.Context, source string, req toolRequest, q outputQuery, re *regexp.Regexp) (followResult, error) {
	timeout := 5
	if q.Timeout != nil {
		timeout = *q.Timeout
	}
	limit := 40
	if q.Limit != nil {
		limit = *q.Limit
	}
	r := followResult{Lines: []queryLine{}}
	cursor := q.Cursor
	budget := queryPageBytes
	first := true
	_, err := t.loadJobOutput(ctx, source, req, time.Duration(timeout)*time.Second, func(v *jobOutputView) (bool, error) {
		r.outputInfo = v.info()
		data := v.data
		if cursor != "" {
			token, _, _ := strings.Cut(cursor, ":")
			n, err := strconv.Atoi(token)
			if err != nil || n < 0 || n > len(data) || cursor != q.followCursor(data[:n]) {
				return false, fmt.Errorf("%w: output prefix or filter changed; restart follow with null cursor", errToolInput)
			}
			r.NextOffset = n
		} else if first && q.Offset != nil {
			n := *q.Offset
			if n > len(data) {
				return false, fmt.Errorf("%w: offset exceeds available bytes", errToolInput)
			}
			r.NextOffset = bytes.LastIndexByte(data[:n], '\n') + 1
		}
		first = false
		r.StopWaiting = v.terminal || v.State == centerprotocol.ResultUnknown || len(data) >= centerprotocol.MaxJobOutput
		number := bytes.Count(data[:r.NextOffset], []byte{'\n'}) + 1
		for r.NextOffset < len(data) {
			start := r.NextOffset
			rest := data[start:]
			i := bytes.IndexByte(rest, '\n')
			end := len(data)
			if i >= 0 {
				end = start + i + 1
				rest = rest[:i]
			} else if !r.StopWaiting {
				break
			}
			line := bytes.TrimSuffix(rest, []byte{'\r'})
			if loc := re.FindIndex(line); loc != nil {
				text, delta, clipped := queryExcerpt(line, loc[0], false)
				row := queryLine{Line: number, Offset: start + delta, Text: text, Match: true, Clipped: clipped}
				raw, _ := json.Marshal(row)
				if len(r.Lines) >= limit || len(raw)+1 > budget {
					break
				}
				budget -= len(raw) + 1
				r.Lines = append(r.Lines, row)
			}
			r.NextOffset = end
			number++
		}
		r.EOF = v.terminal && r.NextOffset == len(data)
		cursor = q.followCursor(data[:r.NextOffset])
		r.NextCursor = cursor
		if r.StopWaiting && r.NextOffset == len(data) {
			r.NextCursor = ""
		}
		return len(r.Lines) > 0 || r.StopWaiting, nil
	})
	return r, err
}
