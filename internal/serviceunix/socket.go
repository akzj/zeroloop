// Package serviceunix provides private same-host service listeners.
package serviceunix

import (
	"errors"
	"net"
	"os"
	"path/filepath"
)

// Listen uses a private directory as the trust boundary. Development clients
// run as the same OS account. It never removes a preexisting socket/path, so a
// second owner cannot take over a running service. After an unclean shutdown,
// remove a stale socket only after confirming the old process is gone.
func Listen(socket string) (net.Listener, error) {
	info, err := os.Lstat(filepath.Dir(socket))
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("service socket directory must be private (0700)")
	}
	l, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socket, 0600); err != nil {
		_ = l.Close()
		return nil, err
	}
	return l, nil
}
