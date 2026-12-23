package compact

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// PreviewLimits controls how much tool I/O is shown to the compact LLM.
// Full tool payloads stay in history; blocks only need intent + magnitude.
type PreviewLimits struct {
	ToolCallChars      int // args preview
	ToolResultChars    int // successful result preview (head+tail)
	ToolResultErrChars int // error / failed result preview
}

// DefaultPreviewLimits keeps tool blocks small enough for intent analysis
// without sending full stdout to the compaction model.
func DefaultPreviewLimits() PreviewLimits {
	return PreviewLimits{
		ToolCallChars:      240,
		ToolResultChars:    400,
		ToolResultErrChars: 800,
	}
}

// ProjectPreview describes a truncated body for compact prompts / dumps.
type ProjectPreview struct {
	TotalChars int    `json:"total_chars"`
	ShownChars int    `json:"shown_chars"`
	Truncated  bool   `json:"truncated"`
	Preview    string `json:"preview"`
}

func projectText(raw string, limit int) ProjectPreview {
	total := utf8.RuneCountInString(raw)
	if limit <= 0 || total <= limit {
		return ProjectPreview{TotalChars: total, ShownChars: total, Truncated: false, Preview: raw}
	}
	preview := headTail(raw, limit)
	return ProjectPreview{
		TotalChars: total,
		ShownChars: utf8.RuneCountInString(preview),
		Truncated:  true,
		Preview:    preview,
	}
}

func formatProjected(label string, p ProjectPreview) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s total_chars=%d shown_chars=%d truncated=%v\n",
		label, p.TotalChars, p.ShownChars, p.Truncated)
	b.WriteString(p.Preview)
	return b.String()
}

// headTail keeps the start and end of s within limit runes.
func headTail(s string, limit int) string {
	if limit < 8 {
		limit = 8
	}
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	head := limit * 2 / 3
	tail := limit - head - 1 // room for ellipsis rune
	if tail < 1 {
		tail = 1
		head = limit - 2
	}
	return string(runes[:head]) + "…" + string(runes[len(runes)-tail:])
}
