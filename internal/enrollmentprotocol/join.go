package enrollmentprotocol

import (
	"crypto/sha256"
	"fmt"
)

// JoinBundle only contains public material. The node generates its private keys locally.
type JoinBundle struct {
	Certificate                              []byte
	Center                                   string
	CenterCA, RenewalCA, NodeCA, BindingRoot []byte
	Workers                                  map[string][]byte
}

func JoinFingerprint(spki []byte) string {
	sum := sha256.Sum256(spki)
	return fmt.Sprintf("%x", sum[:16])
}
