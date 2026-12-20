package apphost

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"strings"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
)

const maxImageBytes = 2 << 20

func (a *App) supportsImages(id string) bool {
	llm, err := a.Settings.LLM(id)
	return err == nil && llm.SupportsImages
}

func validateImage(dataURL string) (string, error) {
	header, encoded, ok := strings.Cut(dataURL, ",")
	if !ok || (header != "data:image/png;base64" && header != "data:image/jpeg;base64") {
		return "", fmt.Errorf("only PNG and JPEG image attachments are supported")
	}
	if len(encoded) > base64.StdEncoding.EncodedLen(maxImageBytes) {
		return "", fmt.Errorf("image exceeds 2 MiB")
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("invalid image encoding")
	}
	if len(data) > maxImageBytes {
		return "", fmt.Errorf("image exceeds 2 MiB")
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || header != "data:image/"+format+";base64" || config.Width <= 0 || config.Height <= 0 || config.Width > 8192 || config.Height > 8192 {
		return "", fmt.Errorf("invalid image type or dimensions (maximum 8192 × 8192)")
	}
	return header + "," + base64.StdEncoding.EncodeToString(data), nil
}

func (a *App) SendImage(ctx context.Context, ref zeroloop.AgentRef, text, dataURL string) error {
	if a.isCompacting(ref) {
		return errCompacting
	}
	if !a.supportsImages(a.agentLLMID(ref)) {
		return fmt.Errorf("this agent's LLM does not support images")
	}
	attachment, err := validateImage(dataURL)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(agentcli.RecvFromEvent{Type: agentcli.RecvFromType, From: agentcli.UserID, Text: text, Image: attachment})
	if err != nil {
		return err
	}
	if _, err := a.Engine.Post(ctx, ref, zeroloop.Event{ID: rand.Text(), Kind: zeroloop.UserMessage, Payload: payload}); err != nil {
		return err
	}
	a.Bus.Publish("recv_from", map[string]any{"from": agentcli.UserID, "text": text, "workspace_id": ref.WorkspaceID, "agent": ref.AgentID, "has_image": true})
	return nil
}
