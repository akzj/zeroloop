package workeragent

import (
	"unicode/utf8"

	"github.com/akzj/zeroloop/internal/centerprotocol"
)

const (
	previewBytes        = 8 << 10
	defaultShellPreview = 4 << 10
)

// A command preview limits the model context, never the stored job output.
// File tools have a separate shared budget for structured sections.
func previewLimit(tool string, requested *int) (int, error) {
	if tool != centerprotocol.ToolExecCommand {
		if requested != nil {
			return 0, errToolInput
		}
		return previewBytes, nil
	}
	if requested == nil {
		return defaultShellPreview, nil
	}
	if *requested < 256 || *requested > previewBytes {
		return 0, errToolInput
	}
	return *requested, nil
}

type jobOutputView struct {
	jobStatus
	data     []byte
	kind     string
	terminal bool
}

type outputInfo struct {
	jobStatus
	OutputBytes int    `json:"output_bytes"`
	Source      string `json:"source"`
	Coverage    string `json:"coverage"`
}

func (v *jobOutputView) info() outputInfo {
	coverage := "snapshot_only"
	switch {
	case v.kind == "none":
		coverage = "not_available"
	case len(v.data) >= centerprotocol.MaxJobOutput:
		coverage = "at_capture_limit_possibly_truncated"
	case v.kind == "final":
		coverage = "stored_final"
	}
	return outputInfo{v.jobStatus, len(v.data), v.kind, coverage}
}

type outputRead struct {
	outputInfo
	Output       string `json:"output"`
	NextOffset   int    `json:"next_offset"`
	EOF          bool   `json:"eof"`
	Tail         string `json:"tail,omitempty"`
	TailOffset   int    `json:"tail_offset,omitempty"`
	OmittedBytes int    `json:"omitted_bytes,omitempty"`
}

// Tail is supplementary: never advance the sequential cursor over unseen bytes.
func (v *jobOutputView) page(offset, size int, preview bool) outputRead {
	r := outputRead{outputInfo: v.info()}
	if preview && offset == 0 && v.terminal && len(v.data) > size && size >= 8 {
		head := size / 4
		start := len(v.data) - (size - head)
		for n := 0; n < 3 && start < len(v.data) && !utf8.RuneStart(v.data[start]); n++ {
			start++
		}
		r.TailOffset = start
		r.Tail, _ = outputPage(v.data, start, len(v.data)-start, true)
		size = head
	}
	r.Output, r.NextOffset = outputPage(v.data, offset, size, v.terminal)
	if preview && offset == 0 {
		end := len(v.data)
		if r.TailOffset > 0 {
			end = r.TailOffset
		}
		r.OmittedBytes = max(0, end-r.NextOffset)
	}
	r.EOF = v.terminal && r.NextOffset >= len(v.data)
	return r
}
