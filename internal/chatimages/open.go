// Package chatimages authenticates and decodes a committed, ordered bundle.
package chatimages

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"strings"
)

var errImage = errors.New("invalid encrypted image")

type Content struct {
	Text string
	URLs []string
}

func Open(scope centerprotocol.ImageScope, ref centerprotocol.ImageRef, text string, key, blob []byte) (*Content, error) {
	const header = centerprotocol.ImageNonceBytes
	if !scope.Valid() || !ref.Valid() || !centerprotocol.ValidContent(ref.Format, ref.Count, text) || len(key) != 32 || len(blob) <= header+16 || len(blob) > centerprotocol.MaxImageBundle || centerprotocol.ImageDigest(blob) != ref.Digest {
		return nil, errImage
	}
	aad := scope.AAD(ref)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errImage
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, errImage
	}
	plain, err := aead.Open(nil, blob[:header], blob[header:], aad)
	if err != nil {
		return nil, errImage
	}
	defer clear(plain)
	var body struct {
		Text   string   `json:"text"`
		Images [][]byte `json:"images"`
	}
	if json.Unmarshal(plain, &body) != nil || len(body.Images) == 0 && strings.TrimSpace(body.Text) == "" {
		return nil, errImage
	}
	images := body.Images
	text = body.Text
	if len(images) != ref.Count {
		return nil, errImage
	}
	var urls []string
	for _, data := range images {
		cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
		if err != nil || (format != "png" && format != "jpeg") || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 8192 || cfg.Height > 8192 || cfg.Width*cfg.Height > 16_000_000 {
			return nil, errImage
		}
		urls = append(urls, "data:image/"+format+";base64,"+base64.StdEncoding.EncodeToString(data))
		clear(data)
	}
	return &Content{Text: text, URLs: urls}, nil
}

// SealReply is used only by the assigned Worker. The DEK never goes to Center.
func SealReply(scope centerprotocol.ImageScope, ref centerprotocol.ImageRef, key []byte, text string) ([]byte, error) {
	if !scope.Valid() || ref.Direction != centerprotocol.ChatAssistant || ref.Format != centerprotocol.SealedMessageFormat || ref.Count != 0 || len(key) != 32 || strings.TrimSpace(text) == "" {
		return nil, errImage
	}
	plain, err := json.Marshal(struct {
		Text string `json:"text"`
	}{text})
	if err != nil {
		return nil, err
	}
	defer clear(plain)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(plain)+aead.NonceSize()+aead.Overhead() > centerprotocol.MaxImageBundle {
		return nil, errImage
	}
	nonce := make([]byte, aead.NonceSize())
	rand.Read(nonce)
	return aead.Seal(nonce, nonce, plain, scope.AAD(ref)), nil
}
