package centerservicetls

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"net/url"
	"os"
	"regexp"
)

// Origin rejects path overrides, credentials and cleartext outside the local
// Unix adapter.
func Origin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" ||
		u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("expected a bare HTTPS service origin")
	}
	return u.String(), nil
}

type Config struct {
	Address     string            `json:"address"`
	Certificate string            `json:"certificate"`
	Key         string            `json:"key"`
	ClientCA    string            `json:"client_ca"`
	Peers       map[string]string `json:"peers"`           // certificate URI SAN -> unique service ID
	Roles       map[string]string `json:"roles,omitempty"` // certificate URI SAN -> application role
}

var centerID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_:.\-]{0,127}$`)

func Load(file string) (Config, *tls.Config, error) {
	var c Config
	f, err := os.Open(file)
	if err != nil {
		return c, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return c, nil, errors.New("invalid service configuration file")
	}
	d := json.NewDecoder(io.LimitReader(f, 64<<10))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil || d.Decode(new(any)) != io.EOF {
		return c, nil, errors.New("invalid service configuration JSON")
	}
	addr, err := netip.ParseAddrPort(c.Address)
	if err != nil || !(addr.Addr().IsLoopback() || addr.Addr().IsPrivate()) || addr.Port() == 0 {
		return c, nil, errors.New("network adapter requires a specified private or loopback address and nonzero port")
	}
	uris := make([]string, 0, len(c.Peers))
	ids := make(map[string]bool, len(c.Peers))
	for raw, id := range c.Peers {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "spiffe" || u.Hostname() == "" || u.Port() != "" || u.User != nil || u.Path == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || !centerID.MatchString(id) || ids[id] {
			return c, nil, errors.New("service peers must bind distinct service IDs to enrolled SPIFFE URI SANs")
		}
		ids[id] = true
		uris = append(uris, raw)
	}
	for uri, role := range c.Roles {
		if c.Peers[uri] == "" || !centerID.MatchString(role) {
			return c, nil, errors.New("service roles require an enrolled peer and a valid role")
		}
	}
	leaf, err := tls.LoadX509KeyPair(c.Certificate, c.Key)
	if err != nil {
		return c, nil, err
	}
	pem, err := os.ReadFile(c.ClientCA)
	if err != nil {
		return c, nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return c, nil, errors.New("no valid service client CA")
	}
	t, err := ServerConfig(leaf, pool, uris)
	return c, t, err
}

func (c Config) PeerURIs() []string {
	out := make([]string, 0, len(c.Peers))
	for id := range c.Peers {
		out = append(out, id)
	}
	return out
}
