// Package chatimages authenticates and decodes a committed, ordered bundle.
package chatimages

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"image"
	_ "image/jpeg"
	_ "image/png"
)

var errImage = errors.New("invalid encrypted image")

func Open(scope centerprotocol.ImageScope, ref centerprotocol.ImageRef, text string, key, blob []byte) ([]string, error) {
	const header = centerprotocol.ImageNonceBytes
	if !scope.Valid() || !ref.Valid() || len(key) != 32 || len(blob) <= header+16 || len(blob) > centerprotocol.MaxImageBundle || centerprotocol.ImageDigest(blob) != ref.Digest {
		return nil, errImage
	}
	aad := scope.AAD(ref, text)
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
	var images [][]byte
	if json.Unmarshal(plain, &images) != nil || len(images) != ref.Count {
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
	return urls, nil
}
