package centerservicetls

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"os"
	"time"

	"github.com/akzj/zeroloop/internal/servicehttp"
)

// DialConfig selects a private HTTPS endpoint and its explicit trust material.
type DialConfig struct {
	Origin      string `json:"origin"`
	ServerName  string `json:"server_name"`
	ServerCA    string `json:"server_ca"`
	Certificate string `json:"certificate"`
	Key         string `json:"key"`
}

func Dial(file string, timeout time.Duration) (string, *http.Client, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	var c DialConfig
	if err := servicehttp.Decode(f, 64<<10, &c); err != nil {
		return "", nil, err
	}
	origin, err := Origin(c.Origin)
	if err != nil {
		return "", nil, err
	}
	cert, err := tls.LoadX509KeyPair(c.Certificate, c.Key)
	if err != nil {
		return "", nil, err
	}
	pem, err := os.ReadFile(c.ServerCA)
	if err != nil {
		return "", nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return "", nil, errors.New("no valid service server CA")
	}
	client, err := Client(cert, pool, c.ServerName, timeout)
	return origin, client, err
}
