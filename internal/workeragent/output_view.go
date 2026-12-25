package workeragent

import (
	"unicode/utf8"

	"github.com/akzj/zeroloop/internal/centerprotocol"
)

const previewBytes = 8 << 10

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
	Output     string `json:"output"`
	NextOffset int    `json:"next_offset"`
	EOF        bool   `json:"eof"`
	Tail       string `json:"tail,omitempty"`
	TailOffset int    `json:"tail_offset,omitempty"`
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
	r.EOF = v.terminal && r.NextOffset >= len(v.data)
	return r
}
