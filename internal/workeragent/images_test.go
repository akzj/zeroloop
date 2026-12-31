package workeragent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/chatimages"
	"github.com/akzj/zeroloop/internal/keyservice"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/pkg/engine"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/protocol"
)

type imageTestHistory []history.Entry

func (h imageTestHistory) Through() history.Seq { return history.Seq(len(h)) }
func (h imageTestHistory) ReadAfter(_ context.Context, n history.Seq) ([]history.Entry, error) {
	return h[n:], nil
}

type imageTestKeys struct{ grant keyservice.ImageGrant }

func (k imageTestKeys) OpenImageKey(_ context.Context, _ centerpolicy.Subject, _ centerprotocol.ImageScope) (*keyservice.ImageGrant, error) {
	g := k.grant
	g.Key = bytes.Clone(g.Key)
	return &g, nil
}

func TestBrowserToWorkerImages(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("requires Node with TypeScript support")
	}
	if exec.Command(node, "--experimental-strip-types", "-e", "void crypto.subtle").Run() != nil {
		t.Skip("requires Node with Web Crypto and TypeScript support")
	}
	key := make([]byte, 32)
	rand.Read(key)
	meta := centerprotocol.ImageRef{Direction: centerprotocol.ChatUser, Format: 4, Version: "0123456789abcdef0123456789abcdef", Wrapped: "d3JhcHBlZA==", Count: 2}
	var pics [][]byte
	for _, c := range []color.RGBA{{255, 0, 0, 255}, {0, 255, 0, 255}} {
		im := image.NewRGBA(image.Rect(0, 0, 3, 2))
		im.Set(0, 0, c)
		var buf bytes.Buffer
		if err := png.Encode(&buf, im); err != nil {
			t.Fatal(err)
		}
		pics = append(pics, buf.Bytes())
	}
	input, _ := json.Marshal(map[string]any{"grant": keyservice.ImageGrant{Key: key, Ref: meta}, "pics": pics})
	cmd := exec.CommandContext(t.Context(), node, "--experimental-strip-types", "--input-type=module", "-e", `
 import {sealImages} from '../../web/src/imageBundle.ts';import {readFileSync} from 'node:fs';
 const {grant,pics}=JSON.parse(readFileSync(0,'utf8'));
 const bundle=await sealImages(grant,'ws','agent','msg','比较两张图',pics.map(s=>Buffer.from(s,'base64')));
 process.stdout.write(bundle.sealed)`)
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stderr = os.Stderr
	encoded, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	data, err := base64.StdEncoding.DecodeString(string(encoded))
	if err != nil {
		t.Fatal(err)
	}
	ref := protocol.AgentRef{WorkspaceID: "ws", AgentID: "agent"}
	meta.Digest = centerprotocol.ImageDigest(data)
	msg := centerprotocol.ImageMessage{ID: "msg", Images: meta}
	archive := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/image-read" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.Write(data)
	}))
	defer archive.Close()
	reader, err := NewImageReader(imageTestKeys{keyservice.ImageGrant{Key: key, Ref: meta, Text: msg.Text}}, archive.Client(), archive.URL)
	if err != nil {
		t.Fatal(err)
	}
	content, err := reader.load(t.Context(), ref, msg)
	if err != nil || content.Text != "比较两张图" || len(content.URLs) != 2 {
		t.Fatal("Web Crypto interop failed", err)
	}
	urls := content.URLs
	for i, url := range urls {
		if url != "data:image/png;base64,"+base64.StdEncoding.EncodeToString(pics[i]) {
			t.Fatal("image changed")
		}
	}
	for _, part := range []string{"workspace", "agent", "message", "caption", "count", "version", "modified"} {
		r, m := ref, msg
		blob := bytes.Clone(data)
		switch part {
		case "workspace":
			r.WorkspaceID = "other"
		case "agent":
			r.AgentID = "other"
		case "message":
			m.ID = "other"
		case "caption":
			m.Text += "x"
		case "count":
			m.Images.Count = 1
		case "version":
			m.Images.Version = strings.Repeat("f", 32)
		case "modified":
			blob[len(blob)-1] ^= 1
			m.Images.Digest = centerprotocol.ImageDigest(blob)
		}
		if _, err := chatimages.Open(centerprotocol.ImageScope{ChatRef: centerprotocol.ChatRef{WorkspaceID: string(r.WorkspaceID), AgentID: string(r.AgentID)}, ID: m.ID}, m.Images, m.Text, key, blob); err == nil {
			t.Fatalf("accepted changed %s", part)
		}
	}
	delivery := storeprotocol.ChatDelivery(storeprotocol.ChatMessage{WorkspaceID: "ws", AgentID: "agent", Kind: storeprotocol.ChatUser, ID: msg.ID, Text: msg.Text, Images: &msg.Images})
	hist := imageTestHistory{{Seq: 1, Message: protocol.Message{Kind: protocol.UserMessage, EventID: delivery.Event.ID, Payload: delivery.Event.Payload}}}
	for _, provider := range []string{"chat", "responses", "messages"} {
		t.Run(provider, func(t *testing.T) {
			seen := make(chan bool, 1)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				body := string(b)
				if provider == "messages" {
					var request dsRequest
					valid := json.Unmarshal(b, &request) == nil && len(request.Messages) == 1 && len(request.Messages[0].Content) == 3
					if valid {
						blocks := request.Messages[0].Content
						valid = blocks[0].Text == content.Text && !strings.Contains(body, "data:image/") && !strings.Contains(body, msg.Images.Digest)
						for i, block := range blocks[1:] {
							valid = valid && block.Type == "image" && block.Source != nil && block.Source.Type == "base64" && block.Source.MediaType == "image/png" && block.Source.Data == base64.StdEncoding.EncodeToString(pics[i])
						}
					}
					seen <- valid
				} else {
					a := strings.Index(body, urls[0])
					z := strings.Index(body, urls[1])
					seen <- a >= 0 && z > a && strings.Contains(body, content.Text) && !strings.Contains(body, msg.Images.Digest)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(400)
				w.Write([]byte(`{"error":{"message":"fixture"}}`))
			}))
			defer server.Close()
			ca := filepath.Join(t.TempDir(), "ca.pem")
			if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
				t.Fatal(err)
			}
			cfg := Config{Provider: provider, BaseURL: server.URL + "/v1", Model: "fixture", CAFile: ca, Timeout: 5 * time.Second}
			if provider == "messages" {
				cfg.Profile = DeepSeekProfile
				cfg.Model = "deepseek-flash"
			}
			model, _, closeModel, err := directModel(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer closeModel()
			guard := guardedModel{Model: model, images: reader}
			out, err := guard.Generate(t.Context(), engine.ModelInput{Agent: ref, History: hist})
			if err == nil || len(out.Exchange.Request) > 0 || bytes.Contains(hist[0].Payload, []byte("base64")) {
				t.Fatal("unexpected data retained")
			}
			select {
			case ok := <-seen:
				if !ok {
					t.Fatal("invalid provider image request")
				}
			default:
				t.Fatal("no model request")
			}
		})
	}
}

func TestBrowserSealedText(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil || exec.Command(node, "--experimental-strip-types", "-e", "void crypto.subtle").Run() != nil {
		t.Skip("requires Node with TypeScript support")
	}
	text := strings.Repeat("机密文字 <b>test</b> 🐾", 4096)
	ref := centerprotocol.ImageRef{Direction: centerprotocol.ChatUser, Format: 4, Version: strings.Repeat("d", 32), Wrapped: "d3JhcHBlZA=="}
	key := make([]byte, 32)
	rand.Read(key)
	input, _ := json.Marshal(keyservice.ImageGrant{Key: key, Ref: ref})
	cmd := exec.CommandContext(t.Context(), node, "--experimental-strip-types", "--input-type=module", "-e", `
 import {sealImages} from '../../web/src/imageBundle.ts';import {readFileSync} from 'node:fs';
 const grant=JSON.parse(readFileSync(0,'utf8'));
 process.stdout.write(JSON.stringify(await sealImages(grant,'ws','a','msg','机密文字 <b>test</b> 🐾'.repeat(4096),[])))`)
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stderr = os.Stderr
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Ref    centerprotocol.ImageRef `json:"ref"`
		Sealed []byte                  `json:"sealed"`
	}
	if json.Unmarshal(raw, &body) != nil || body.Ref != ref || bytes.Contains(raw, []byte("机密文字")) {
		t.Fatal("bad sealed text request")
	}
	ref.Digest = centerprotocol.ImageDigest(body.Sealed)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(body.Sealed) }))
	defer server.Close()
	reader, err := NewImageReader(imageTestKeys{keyservice.ImageGrant{Key: key, Ref: ref}}, server.Client(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	event := storeprotocol.ChatDelivery(storeprotocol.ChatMessage{ID: "msg", WorkspaceID: "ws", AgentID: "a", Images: &ref, Kind: storeprotocol.ChatUser}).Event
	hist := imageTestHistory{{Seq: 1, Message: protocol.Message{EventID: event.ID, Kind: event.Kind, Payload: event.Payload}}}
	private := imageHistory{History: hist, reader: reader, ref: protocol.AgentRef{WorkspaceID: "ws", AgentID: "a"}}
	entries, err := private.ReadAfter(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	var got string
	if json.Unmarshal(entries[0].Payload, &got) != nil || got != text || bytes.Contains(hist[0].Payload, []byte("机密文字")) {
		t.Fatal("sealed message not isolated")
	}
	hist[0].SourceAgent = private.ref.AgentID
	private.ref.AgentID = "branch"
	entries, err = private.ReadAfter(t.Context(), 0)
	if err != nil || json.Unmarshal(entries[0].Payload, &got) != nil || got != text {
		t.Fatal("branch lost sealed input", err)
	}
}
