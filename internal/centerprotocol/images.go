package centerprotocol

import (
	"crypto/sha256"
	"fmt"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"regexp"
)

const MaxImageBundle = 12 << 20

// MaxMessageRequest includes the base64-encoded bundle and JSON metadata.
const MaxMessageRequest = 17 << 20
const ImageNonceBytes = 12

// ImageScope is stable across worker changes. The immutable message owns one bundle.
type ImageScope struct {
	ChatRef
	ID string `json:"id"`
}

const SealedMessageFormat = 4

type ImageRef struct {
	Direction ChatKind `json:"direction"`
	Format    int      `json:"format,omitempty"`
	Digest    string   `json:"digest"`
	Count     int      `json:"count"`
	Version   string   `json:"version"`
	Wrapped   string   `json:"wrapped"`
}

var imageDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)
var imageVersion = regexp.MustCompile(`^[0-9a-f]{32}$`)
var imageID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_:.\-]{0,127}$`)

func (q ImageScope) Valid() bool {
	return imageID.MatchString(q.WorkspaceID) && imageID.MatchString(q.AgentID) && imageID.MatchString(q.ID)
}
func (r ImageRef) Valid() bool {
	return (r.Direction == ChatUser || r.Direction == ChatAssistant && r.Count == 0) && imageDigest.MatchString(r.Digest) && imageVersion.MatchString(r.Version) && ValidContent(r.Format, r.Count, "") && len(r.Wrapped) > 0 && len(r.Wrapped) <= 2048
}

func ValidContent(format, count int, text string) bool {
	return format == SealedMessageFormat && count >= 0 && count <= 4 && text == ""
}
func ReplyID(ws, agent, recipient, delivery string) string {
	return ImageDigest([]byte(ws + "\x00" + agent + "\x00" + recipient + "\x00" + delivery))
}
func ImageDigest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
func (q ImageScope) AAD(r ImageRef) []byte {
	return []byte(fmt.Sprintf("zeroloop-message-v4\n%s\n%s\n%s\n%s\n%s\n%d", q.WorkspaceID, q.AgentID, q.ID, r.Direction, r.Version, r.Count))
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
