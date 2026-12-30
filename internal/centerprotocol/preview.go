package centerprotocol

import "fmt"

const (
	MaxPreviewBytes  = 128 << 10
	MaxPreviewBlocks = 4096
)

type PreviewCursor struct {
	Attempt string `json:"attempt"`
	Offset  int    `json:"offset"`
}

func (c PreviewCursor) Valid() bool {
	return imageID.MatchString(c.Attempt) && c.Offset >= 0 && c.Offset <= MaxPreviewBytes
}

type PreviewBlock struct {
	ChatRef
	PreviewCursor
	Sealed []byte `json:"sealed,omitempty"`
	Clear  bool   `json:"clear,omitempty"`
}

// AES-GCM with a prefixed 12-byte nonce and a 16-byte tag.
func (b PreviewBlock) Size() int {
	if len(b.Sealed) == 0 {
		return 0
	}
	return len(b.Sealed) - 28
}

func (b PreviewBlock) Valid() bool {
	return (ImageScope{ChatRef: b.ChatRef, ID: b.Attempt}).Valid() && b.PreviewCursor.Valid() &&
		(len(b.Sealed) == 0 || !b.Clear && b.Size() > 0 && b.Size() <= MaxPreviewBytes-b.Offset)
}

func (b PreviewBlock) AAD() []byte {
	return []byte(fmt.Sprintf("zeroloop-preview\n%s\n%s\n%s\n%d", b.WorkspaceID, b.AgentID, b.Attempt, b.Offset))
}
