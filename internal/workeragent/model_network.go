package workeragent

import (
	"errors"
	"net"
	"net/netip"
	"strings"
	"syscall"
	"time"

	sp "github.com/akzj/zeroloop/internal/storeprotocol"
)

var errModelNetworkDenied = errors.New("model endpoint blocked by Worker network policy")

// ModelNetworkPolicy applies to user-supplied endpoints. Its zero value
// permits public addresses only. A base URL includes the port and path.
type ModelNetworkPolicy struct {
	dev     bool
	trusted map[string]bool
}

func NewModelNetworkPolicy(dev bool, raw string) (ModelNetworkPolicy, error) {
	p := ModelNetworkPolicy{dev: dev, trusted: make(map[string]bool)}
	if strings.TrimSpace(raw) == "" {
		return p, nil
	}
	for _, item := range strings.Split(raw, ",") {
		base := strings.TrimRight(strings.TrimSpace(item), "/")
		if !sp.ValidModelBaseURL(base) {
			return ModelNetworkPolicy{}, errors.New("invalid HTTPS base URL in ZEROLOOP_LLM_TRUSTED_BASE_URLS")
		}
		p.trusted[base] = true
	}
	return p, nil
}

// Control checks every resolved IP, including fallback addresses and new
// connections after DNS changes. Never allow loopback or link-local targets.
func (p ModelNetworkPolicy) dialer(base string) *net.Dialer {
	private := p.dev || p.trusted[strings.TrimRight(base, "/")]
	return &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		dst, err := netip.ParseAddrPort(address)
		if err != nil {
			return errModelNetworkDenied
		}
		ip := dst.Addr().Unmap()
		if sp.PublicModelIP(ip) || (private && ip.Zone() == "" && ip.IsPrivate()) {
			return nil
		}
		return errModelNetworkDenied
	}}
}
