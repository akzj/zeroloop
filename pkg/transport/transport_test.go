package transport_test

import (
	"testing"

	"github.com/akzj/zeroloop/internal/transporttest"
	"github.com/akzj/zeroloop/pkg/transport"
)

func TestMemoryContract(t *testing.T) {
	transporttest.Contract(t, func(t *testing.T) (transport.Channel, transport.Channel) {
		return transporttest.MemoryPair(t.Context())
	})
}
