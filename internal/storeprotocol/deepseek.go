package storeprotocol

import (
	"math"
	"slices"
)

const MaxInlineImageBytes = 20 << 20
const MaxRequestImages = 600

// DeepSeekOptions belongs only to Messages. Nil values preserve provider defaults.
type DeepSeekOptions struct {
	StreamIdleTimeoutMS        int64    `json:"stream_idle_timeout_ms,omitempty" toml:"stream_idle_timeout_ms"`
	MaxInlineRequestImageBytes int      `json:"max_inline_request_image_bytes,omitempty" toml:"max_inline_request_image_bytes"`
	MaxImagesPerRequest        int      `json:"max_images_per_request,omitempty" toml:"max_images_per_request"`
	MaxTokens                  int64    `json:"max_tokens,omitempty" toml:"max_tokens"`
	Temperature                *float64 `json:"temperature,omitempty" toml:"temperature"`
	StopSequences              []string `json:"stop_sequences,omitempty" toml:"stop_sequences"`
	ImageInput                 *bool    `json:"image_input,omitempty" toml:"image_input"`
	HarnessHeaders             *bool    `json:"harness_headers,omitempty" toml:"harness_headers"`
}

func (d *DeepSeekOptions) ValidFor(api string) bool {
	if d == nil {
		return true
	}
	if api != "messages" || d.MaxTokens < 0 || d.MaxTokens > 256000 || len(d.StopSequences) > 16 {
		return false
	}
	if d.StreamIdleTimeoutMS < 0 || d.StreamIdleTimeoutMS > 86400000 || d.MaxInlineRequestImageBytes < 0 || d.MaxInlineRequestImageBytes > MaxInlineImageBytes || d.MaxImagesPerRequest < 0 || d.MaxImagesPerRequest > MaxRequestImages {
		return false
	}
	if t := d.Temperature; t != nil && (math.IsNaN(*t) || *t < 0 || *t > 2) {
		return false
	}
	for _, s := range d.StopSequences {
		if len(s) == 0 || len(s) > 256 {
			return false
		}
	}
	return true
}

func copyValue[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func (p LLMProfile) Clone() LLMProfile {
	if d := p.DeepSeek; d != nil {
		v := *d
		v.Temperature = copyValue(d.Temperature)
		v.ImageInput = copyValue(d.ImageInput)
		v.HarnessHeaders = copyValue(d.HarnessHeaders)
		v.StopSequences = slices.Clone(d.StopSequences)
		p.DeepSeek = &v
	}
	return p
}
