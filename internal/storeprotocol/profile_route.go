package storeprotocol

import (
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var modelID = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:/+@-]{0,255}$`)

// CatalogKey identifies the server's protocol and endpoint even when a proxy
// uses a different model name. Custom endpoints have no catalog key.
func (p LLMProfile) CatalogKey() string {
	if p.BaseURL != "" {
		return ""
	}
	if p.Preset != "" {
		return p.Preset
	}
	return p.Model
}

func (s ModelSettings) ValidFor(api string) bool {
	if !s.DeepSeek.ValidFor(api) || s.ContextWindow < 0 || s.AutoCompact < 0 || s.ContextWindow > 9007199254740991 || s.AutoCompact > 9007199254740991 || (s.ContextWindow > 0 && s.AutoCompact >= s.ContextWindow) {
		return false
	}
	if api == "chat" && s.AutoCompact != 0 {
		return false
	}
	switch s.Effort {
	case "", "low", "high":
		return true
	case "off", "max":
		return api == "messages"
	case "medium", "xhigh":
		return api == "chat" || api == "responses"
	}
	return false
}

func (p LLMProfile) ValidRoute() bool {
	if !modelID.MatchString(p.Model) {
		return false
	}
	if p.BaseURL == "" {
		return p.ModelSettings == (ModelSettings{}) && p.WireAPI == "" && SupportedModel(p.CatalogKey())
	}
	if !p.ValidFor(p.WireAPI) || (p.Preset != "" && !SupportedModel(p.Preset)) {
		return false
	}
	switch p.WireAPI {
	case "responses", "chat", "messages":
	default:
		return false
	}
	return ValidModelBaseURL(p.BaseURL)
}

func ValidModelBaseURL(base string) bool {
	if len(base) > 1024 {
		return false
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawPath != "" || strings.ContainsAny(base, "?#%\\ ") || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return false
		}
	}
	// This validates the URL only. The Worker checks every resolved address
	// immediately before connecting, under its own deployment policy.
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.IsPrivate() || PublicModelIP(ip)
	}
	return host != "" && host != "localhost" && !strings.HasSuffix(host, ".localhost")
}

var reservedNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("2002::/16"),
}

// PublicModelIP also applies to the actual socket destination after DNS resolution.
func PublicModelIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" {
		return false
	}
	for _, n := range reservedNetworks {
		if n.Contains(ip) {
			return false
		}
	}
	return true
}
