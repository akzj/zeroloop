package apphost

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"testing"
)

func TestValidateImage(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(buf.Bytes())
	good := "data:image/png;base64," + encoded
	if got, err := validateImage(good); err != nil || got != good {
		t.Fatalf("valid image: %v", err)
	}
	for _, invalid := range []string{"https://example.test/image.png", "data:image/jpeg;base64," + encoded, "data:image/png;base64,broken"} {
		if _, err := validateImage(invalid); err == nil {
			t.Fatal("accepted invalid image")
		}
	}
}
