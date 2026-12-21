package centerpolicy

import (
	"net/netip"
)

// IPAction is evaluated from verified peer or trusted-proxy addresses only.
type IPAction string

const (
	IPAlert   IPAction = "alert"
	IPReject  IPAction = "reject"
	IPSuspend IPAction = "suspend"
)

// IPPolicy maps exact prefixes to actions. Unknown addresses alert by default;
// invalid external auth must not auto-revoke through this path.
type IPPolicy struct {
	Rules []IPRule
}

type IPRule struct {
	Prefix netip.Prefix `json:"prefix"`
	Action IPAction     `json:"action"`
}

func (p IPPolicy) Evaluate(addr netip.Addr) IPAction {
	if !addr.IsValid() {
		return IPAlert
	}
	for _, r := range p.Rules {
		if r.Prefix.Contains(addr) {
			return r.Action
		}
	}
	return IPAlert
}
