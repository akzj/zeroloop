package centerstoreunix

import (
	"net"

	"github.com/akzj/zeroloop/internal/serviceunix"
)

// Listen confines the development Store to a private Unix socket.
func Listen(socket string) (net.Listener, error) { return serviceunix.Listen(socket) }
