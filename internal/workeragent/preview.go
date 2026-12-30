package workeragent

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
)

// Each publisher belongs to an inference, independent of socket generations.
type PreviewChannel struct {
	Keys interface {
		RegisterPreviewKey(context.Context, centerprotocol.ImageScope, []byte) error
	}
	Sender interface {
		SendPreview(context.Context, centerprotocol.PreviewBlock) (int, error)
	}
}

type draftFrame struct {
	centerprotocol.ChatRef
	centerprotocol.PreviewCursor
	Delta string
	Clear bool
}

type encryptedPublisher struct {
	*PreviewChannel
	scope   centerprotocol.ImageScope
	key     [32]byte
	refresh time.Time
}

func (p *encryptedPublisher) PublishPreview(ctx context.Context, f draftFrame) (int, error) {
	b := centerprotocol.PreviewBlock{ChatRef: f.ChatRef, PreviewCursor: f.PreviewCursor, Clear: f.Clear}
	if f.Clear {
		return p.Sender.SendPreview(ctx, b)
	}
	scope := centerprotocol.ImageScope{ChatRef: f.ChatRef, ID: f.Attempt}
	if scope != p.scope {
		p.scope = scope
		rand.Read(p.key[:])
		p.refresh = time.Time{}
	}
	if time.Now().After(p.refresh) {
		if err := p.Keys.RegisterPreviewKey(ctx, scope, p.key[:]); err != nil {
			return 0, err
		}
		p.refresh = time.Now().Add(30 * time.Second)
	}
	if f.Delta != "" {
		block, err := aes.NewCipher(p.key[:])
		if err != nil {
			return 0, err
		}
		aead, err := cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			return 0, err
		}
		b.Sealed = aead.Seal(nil, nil, []byte(f.Delta), b.AAD())
	}
	return p.Sender.SendPreview(ctx, b)
}
