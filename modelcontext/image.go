package modelcontext

import "encoding/json"

// ImageInput extracts a user attachment and returns the original message
// envelope without the image data, so the provider can encode it separately.
func ImageInput(payload json.RawMessage) (string, json.RawMessage) {
	var value map[string]json.RawMessage
	if json.Unmarshal(payload, &value) != nil {
		return "", payload
	}
	var image string
	if json.Unmarshal(value["image"], &image) != nil || image == "" {
		return "", payload
	}
	delete(value, "image")
	text, _ := json.Marshal(value)
	return image, text
}
