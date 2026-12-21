package centerpolicy

import (
	"net/netip"
	"testing"
)

func TestIPPolicyDefaultsToAlertNotRevoke(t *testing.T) {
	p := IPPolicy{Rules: []IPRule{{Prefix: netip.MustParsePrefix("203.0.113.0/24"), Action: IPReject}}}
	if got := p.Evaluate(netip.MustParseAddr("203.0.113.10")); got != IPReject {
		t.Fatalf("got %s", got)
	}
	if got := p.Evaluate(netip.MustParseAddr("198.51.100.1")); got != IPAlert {
		t.Fatalf("unknown should alert, got %s", got)
	}
	if got := p.Evaluate(netip.Addr{}); got != IPAlert {
		t.Fatalf("invalid should alert, got %s", got)
	}
}
