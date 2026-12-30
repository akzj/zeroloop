package workeragent

import (
	"encoding/json"
	"strings"

	"github.com/akzj/zeroloop/protocol"
)

// Native Messages terminates at message_stop. Partial tool inputs and private
// deltas must never reach preview delivery or dispatch.
type dsStream struct {
	result                   dsResponse
	started, active, done    bool
	content, part, signature strings.Builder
	size                     int
}

func (s *dsStream) add(data []byte) (string, error) {
	var e struct {
		Type    string
		Message dsResponse
		Index   int
		Block   dsBlock `json:"content_block"`
		Usage   json.RawMessage
		Delta   struct {
			Type, Text, Thinking, Signature string
			JSON                            string `json:"partial_json"`
			Stop                            string `json:"stop_reason"`
		}
	}
	if json.Unmarshal(data, &e) != nil {
		return "", protocol.ErrModelProtocol
	}
	bad := protocol.ErrModelProtocol
	if !s.started && e.Type != "message_start" && e.Type != "ping" {
		return "", bad
	}
	switch e.Type {
	case "ping":
		return "", nil
	case "message_start":
		if s.started || len(e.Message.Content) != 0 {
			return "", bad
		}
		s.started = true
		s.result = e.Message
	case "content_block_start":
		if s.active || s.result.Stop != "" || e.Index != len(s.result.Content) || e.Index >= 96 {
			return "", bad
		}
		s.active = true
		s.part.Reset()
		s.signature.Reset()
		s.result.Content = append(s.result.Content, e.Block)
	case "content_block_delta", "content_block_stop":
		if !s.active || e.Index != len(s.result.Content)-1 {
			return "", bad
		}
		b := &s.result.Content[e.Index]
		if e.Type == "content_block_stop" {
			s.active = false
			switch b.Type {
			case "thinking":
				b.Thinking += s.part.String()
				b.Signature += s.signature.String()
			case "text":
				b.Text += s.part.String()
			case "tool_use":
				if s.part.Len() > 0 {
					b.Input = json.RawMessage(s.part.String())
				}
				if !json.Valid(b.Input) {
					return "", bad
				}
			default:
				return "", bad
			}
			return "", nil
		}
		d := e.Delta
		s.size += len(d.Text) + len(d.Thinking) + len(d.Signature) + len(d.JSON)
		if s.size > maxProviderBody {
			return "", bad
		}
		switch {
		case b.Type == "thinking" && d.Type == "thinking_delta":
			s.part.WriteString(d.Thinking)
		case b.Type == "thinking" && d.Type == "signature_delta":
			s.signature.WriteString(d.Signature)
		case b.Type == "tool_use" && d.Type == "input_json_delta":
			s.part.WriteString(d.JSON)
		case b.Type == "text" && d.Type == "text_delta":
			s.part.WriteString(d.Text)
			s.content.WriteString(d.Text)
			return d.Text, nil
		default:
			return "", bad
		}
	case "message_delta":
		if s.active {
			return "", bad
		}
		if e.Delta.Stop != "" {
			s.result.Stop = e.Delta.Stop
		}
		if e.Usage != nil && json.Unmarshal(e.Usage, &s.result.Usage) != nil {
			return "", bad
		}
	case "message_stop":
		if s.active || s.result.Stop == "" || len(s.result.Content) == 0 {
			return "", bad
		}
		s.done = true
	default:
		return "", bad
	}
	return "", nil
}
