package store

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestImageMessageFirstDeliveryAndIsolation(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "store.json")
	s, err := OpenJSON(path)
	if err != nil {
		t.Fatal(err)
	}
	owner := centerpolicy.Subject{Issuer: "https://fixture.test", ID: "owner"}
	if _, err = s.CreateWorkspace(ctx, owner, "ws"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		if _, err = s.CreateAgent(ctx, owner, "ws", id, id); err != nil {
			t.Fatal(err)
		}
		if _, err = s.RegisterWorker(ctx, id, [32]byte{1}); err != nil {
			t.Fatal(err)
		}
	}
	route, err := s.ResolveWorkspaceContext(ctx, owner, "ws")
	if err != nil || route.WorkerID != "" {
		t.Fatal(route, err)
	}
	digest := centerprotocol.ImageDigest([]byte("sealed"))
	msg := storeprotocol.ChatMessage{ID: "pic", WorkspaceID: "ws", AgentID: "a", Kind: storeprotocol.ChatUser, Images: &centerprotocol.ImageRef{Direction: centerprotocol.ChatUser, Format: 4, Version: "0123456789abcdef0123456789abcdef", Wrapped: "d3JhcHBlZA==", Digest: digest, Count: 2}}
	legacy := msg
	legacy.Images = nil
	legacy.Text = "plaintext"
	if _, e := s.AppendMessage(ctx, owner, legacy); !errors.Is(e, storeprotocol.ErrInvalid) {
		t.Fatal("plaintext accepted")
	}
	for _, format := range []int{0, 3} {
		bad := *msg.Images
		bad.Format = format
		legacy = msg
		legacy.Images = &bad
		if _, e := s.AppendMessage(ctx, owner, legacy); !errors.Is(e, storeprotocol.ErrInvalid) {
			t.Fatal("old format accepted")
		}
	}
	for range 2 {
		if _, err = s.AppendMessage(ctx, owner, msg); err != nil {
			t.Fatal(err)
		}
	}
	msg.Images.Digest = centerprotocol.ImageDigest([]byte("replacement"))
	if _, err = s.AppendMessage(ctx, owner, msg); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("replacement: %v", err)
	}
	msg.Images.Version = "bad"
	msg.ID = "other"
	if _, err = s.AppendMessage(ctx, owner, msg); err == nil {
		t.Fatal("accepted invalid version")
	}
	s, err = OpenJSON(path)
	if err != nil {
		t.Fatal(err)
	}
	items, err := s.NextInbox(ctx, storeprotocol.InboxRequest{WorkerID: "a"})
	if err != nil || len(items) != 1 {
		t.Fatal(err, len(items))
	}
	var ref centerprotocol.ImageMessage
	if json.Unmarshal(items[0].Event.Payload, &ref) != nil || ref.Images.Digest != digest || ref.ID != "pic" {
		t.Fatal("bad image reference")
	}
	origin := storeprotocol.ChatOrigin{ChatRef: storeprotocol.ChatRef{WorkspaceID: "ws", AgentID: "a"}, WorkerID: "a", EventID: "pic", ImageDigest: digest}
	if _, err = s.ResolveAgentScope(ctx, origin); err != nil {
		t.Fatal(err)
	}
	record, err := s.ImageAccess(ctx, centerprotocol.ImageScope{ChatRef: origin.ChatRef, ID: "pic"})
	if err != nil || record.Owner != owner || record.Worker != "a" || !record.Exists || record.Ref != ref.Images {
		t.Fatalf("invalid image record: %v", err)
	}
	sealed := storeprotocol.ChatMessage{ID: "text", WorkspaceID: "ws", AgentID: "a", Kind: storeprotocol.ChatUser, Text: "reject plaintext", Images: &centerprotocol.ImageRef{Direction: centerprotocol.ChatUser, Format: 4, Version: "0123456789abcdef0123456789abcdef", Wrapped: "d3JhcHBlZA==", Digest: digest}}
	if _, err = s.AppendMessage(ctx, owner, sealed); !errors.Is(err, storeprotocol.ErrInvalid) {
		t.Fatalf("plaintext accepted: %v", err)
	}
	sealed.Text = ""
	if _, err = s.AppendMessage(ctx, owner, sealed); err != nil {
		t.Fatal(err)
	}
	for _, field := range []*string{&origin.WorkerID, &origin.AgentID, &origin.EventID, &origin.ImageDigest, &origin.WorkspaceID} {
		old := *field
		*field = "b"
		_, err = s.ResolveAgentScope(ctx, origin)
		*field = old
		if err == nil {
			t.Fatal("accepted invalid scope")
		}
	}
}
