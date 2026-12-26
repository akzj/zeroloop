package centerprotocol

import (
	"crypto/sha256"
	"fmt"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"regexp"
)

const MaxImageBundle = 12 << 20
const ImageNonceBytes = 12

// ImageScope is stable across worker changes. The immutable message owns one bundle.
type ImageScope struct {
	ChatRef
	ID string `json:"id"`
}

const SealedMessageFormat = 3

type ImageRef struct {
	Format  int    `json:"format,omitempty"`
	Digest  string `json:"digest"`
	Count   int    `json:"count"`
	Version string `json:"version"`
	Wrapped string `json:"wrapped"`
}

var imageDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)
var imageVersion = regexp.MustCompile(`^[0-9a-f]{32}$`)
var imageID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_:.\-]{0,127}$`)

func (q ImageScope) Valid() bool {
	return imageID.MatchString(q.WorkspaceID) && imageID.MatchString(q.AgentID) && imageID.MatchString(q.ID)
}
func (r ImageRef) Valid() bool {
	return imageDigest.MatchString(r.Digest) && imageVersion.MatchString(r.Version) && ValidContent(r.Format, r.Count, "") && len(r.Wrapped) > 0 && len(r.Wrapped) <= 2048
}

// Format zero is the original v2 image array with a public caption.
func ValidContent(format, count int, text string) bool {
	switch format {
	case 0:
		return count >= 1 && count <= 4 && len(text) <= 8192
	case SealedMessageFormat:
		return count >= 0 && count <= 4 && text == ""
	}
	return false
}
func ImageDigest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
func (q ImageScope) AAD(r ImageRef, text string) []byte {
	if r.Format == SealedMessageFormat {
		return []byte(fmt.Sprintf("zeroloop-message-v3\n%s\n%s\n%s\n%s\n%d", q.WorkspaceID, q.AgentID, q.ID, r.Version, r.Count))
	}
	return []byte(fmt.Sprintf("zeroloop-images-v2\n%s\n%s\n%s\n%s\n%d\n%s", q.WorkspaceID, q.AgentID, q.ID, r.Version, r.Count, text))
}

type ImageMessage struct {
	ID     string   `json:"id"`
	Text   string   `json:"text"`
	Images ImageRef `json:"images"`
}

// This projection is only returned on the Key Service's Store channel.
type ImageAccess struct {
	Owner  centerpolicy.Subject
	Worker string
	Exists bool
	Text   string
	Ref    ImageRef
}
