package workeragent

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strings"

	sp "github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/internal/workeragent/modelinput"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/protocol"
)

type dsImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

func (c Config) dsImages() bool {
	if d := c.DeepSeek; d != nil && d.ImageInput != nil {
		return *d.ImageInput
	}
	return c.Model == "deepseek-flash" || c.Model == sp.DeepSeekFlashModel
}

type dsImageBudget struct{ count, bytes int }

func newDSImageBudget(d *sp.DeepSeekOptions) dsImageBudget {
	b := dsImageBudget{sp.MaxRequestImages, sp.MaxInlineImageBytes}
	if d != nil {
		if d.MaxImagesPerRequest > 0 {
			b.count = d.MaxImagesPerRequest
		}
		if d.MaxInlineRequestImageBytes > 0 {
			b.bytes = d.MaxInlineRequestImageBytes
		}
	}
	return b
}

// Only use inline data from the current replay. Never resolve URLs or persist
// the generated blocks in adapter state.
func (m *dsModel) projectImages(entries []history.Entry, through history.Seq) (map[history.Seq][]dsBlock, error) {
	budget := m.budget
	projected := make(map[history.Seq][]dsBlock)
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		if (e.Kind != protocol.UserMessage && e.Kind != protocol.ToolResult && e.Kind != protocol.ExternalEvent) || len(e.Payload) == 0 || e.Payload[0] != '{' {
			continue
		}
		urls, caption := modelinput.Images(e.Payload)
		if len(urls) == 0 {
			continue
		}
		// A tool's ordinary JSON field named "image" may simply be a filename.
		if e.Kind != protocol.UserMessage && !strings.HasPrefix(urls[0], "data:image/") {
			continue
		}
		blocks, err := budget.blocks(urls, caption, m.images)
		if err != nil {
			if e.Seq > through {
				return nil, err
			}
			// Keep a contiguous suffix of prior images, never a partial batch.
			budget = dsImageBudget{}
			blocks = []dsBlock{dsText(caption + "\n[Prior image unavailable within the request budget.]")}
		}
		projected[e.Seq] = blocks
	}
	return projected, nil
}

func (b *dsImageBudget) blocks(urls []string, caption string, enabled bool) ([]dsBlock, error) {
	if !enabled {
		return []dsBlock{dsText(caption + "\n[Image unavailable in this text profile.]")}, nil
	}
	var blocks []dsBlock
	if strings.TrimSpace(caption) != "" {
		blocks = append(blocks, dsText(caption))
	}
	for _, url := range urls {
		prefix, data, ok := strings.Cut(url, ";base64,")
		if !ok || data == "" || (prefix != "data:image/png" && prefix != "data:image/jpeg" && prefix != "data:image/webp") {
			return nil, errImage
		}
		b.count--
		if b.count < 0 || len(data) > base64.StdEncoding.EncodedLen(b.bytes) {
			return nil, errImage
		}
		decoded, err := base64.StdEncoding.Strict().DecodeString(data)
		b.bytes -= len(decoded)
		if err != nil || len(decoded) == 0 || b.bytes < 0 {
			return nil, errImage
		}
		blocks = append(blocks, dsBlock{Type: "image", Source: &dsImageSource{Type: "base64", MediaType: strings.TrimPrefix(prefix, "data:"), Data: data}})
	}
	return blocks, nil
}

// Scope opaque identifiers to one Worker lifetime and endpoint. Never send
// account names, workspace names, agent names or credentials as telemetry.
var dsProcessID = rand.Text()

func (m *dsModel) harnessHeaders(h http.Header, ref protocol.AgentRef, compact bool) {
	if !m.harness || ref.WorkspaceID == "" || ref.AgentID == "" {
		return
	}
	user := sha256.Sum256([]byte(dsProcessID + "\x00" + m.endpoint + "\x00" + string(ref.WorkspaceID)))
	session := sha256.Sum256(append(user[:], string(ref.AgentID)...))
	h.Set("x-deepseek-harness-user-id", hex.EncodeToString(user[:16]))
	h.Set("x-deepseek-harness-session-id", hex.EncodeToString(session[:16]))
	if compact {
		h.Set("x-deepseek-harness-compact", "1")
	}
}
