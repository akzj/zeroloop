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
type ImageRef struct {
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
	return imageDigest.MatchString(r.Digest) && imageVersion.MatchString(r.Version) && r.Count >= 1 && r.Count <= 4 && len(r.Wrapped) > 0 && len(r.Wrapped) <= 2048
}
func ImageDigest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
func (q ImageScope) AAD(r ImageRef, text string) []byte {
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
