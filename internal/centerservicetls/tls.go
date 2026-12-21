// Package centerservicetls authenticates Center-to-service links. It does not
// authenticate Executor or Worker connections or grant application permissions.
package centerservicetls

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"time"
)

// ServerConfig accepts only clients with a verified leaf and exactly one
// explicitly enrolled URI SAN. Supply service-specific roots (not system roots).
// Use an independent configuration source; caller headers are not identities.
func ServerConfig(cert tls.Certificate, roots *x509.CertPool, peers []string) (*tls.Config, error) {
	if len(cert.Certificate) == 0 || roots == nil || len(peers) == 0 {
		return nil, errors.New("service mTLS requires a server certificate, private client roots and enrolled peers")
	}
	allowed := make(map[string]bool, len(peers))
	for _, peer := range peers {
		if peer == "" || allowed[peer] {
			return nil, errors.New("invalid service peer identity")
		}
		allowed[peer] = true
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, ClientCAs: roots.Clone(),
		ClientAuth: tls.RequireAndVerifyClientCert, SessionTicketsDisabled: true,
		VerifyConnection: func(c tls.ConnectionState) error {
			if len(c.VerifiedChains) == 0 || len(c.PeerCertificates) == 0 {
				return errors.New("no verified service peer")
			}
			ids := c.PeerCertificates[0].URIs
			if len(ids) != 1 || !allowed[ids[0].String()] {
				return errors.New("service peer is not enrolled")
			}
			return nil
		},
	}, nil
}

// Client requires dedicated service roots and an explicit DNS identity. This
// allows dialing an isolated IP while validating the expected service hostname.
func Client(cert tls.Certificate, roots *x509.CertPool, name string, timeout time.Duration) (*http.Client, error) {
	if len(cert.Certificate) == 0 || roots == nil || name == "" || timeout <= 0 {
		return nil, errors.New("service mTLS requires a client certificate, private server roots, server name and timeout")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, RootCAs: roots.Clone(), ServerName: name}
	return &http.Client{Transport: httpsOnly{tr}, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

// Refuse accidental plaintext use of the authenticated service client.
type httpsOnly struct{ *http.Transport }

func (h httpsOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" {
		return nil, errors.New("service mTLS requires HTTPS")
	}
	return h.Transport.RoundTrip(r)
}

// PeerID returns the single URI SAN from a TLS-verified leaf. It never reads
// proxy headers. Handlers must still authorize the returned identity.
func PeerID(r *http.Request) string {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.PeerCertificates) == 0 {
		return ""
	}
	ids := r.TLS.PeerCertificates[0].URIs
	if len(ids) != 1 {
		return ""
	}
	return ids[0].String()
}
