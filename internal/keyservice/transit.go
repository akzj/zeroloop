package keyservice

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/centersecret"
)

var identifier = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

type transit struct {
	base, token string
	http        *http.Client
}

func NewTransit(address, key, token string) (*transit, error) {
	u, err := url.Parse(address)
	if err != nil || u.User != nil || u.Hostname() == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))) ||
		!identifier.MatchString(key) || token == "" {
		return nil, errors.New("invalid Vault Transit configuration")
	}
	return &transit{base: address + "/v1/transit/", token: token, http: &http.Client{
		Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (v *transit) call(ctx context.Context, action, key string, binding []byte, field, value string) (struct{ Ciphertext, Plaintext string }, error) {
	var response struct {
		Data struct{ Ciphertext, Plaintext string }
	}
	body, err := json.Marshal(map[string]string{"context": base64.StdEncoding.EncodeToString(binding), field: value})
	if err != nil {
		return response.Data, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.base+action+"/"+key, bytes.NewReader(body))
	if err != nil {
		return response.Data, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Vault-Token", v.token)
	res, err := v.http.Do(req)
	if err != nil {
		return response.Data, ErrUnavailable
	}
	defer res.Body.Close()
	if action == "decrypt" && res.StatusCode == http.StatusBadRequest {
		return response.Data, ErrDenied
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&response) != nil {
		return response.Data, ErrUnavailable
	}
	return response.Data, nil
}

func (v *transit) Wrap(ctx context.Context, key string, binding, data []byte) ([]byte, error) {
	res, err := v.call(ctx, "encrypt", key, binding, "plaintext", base64.StdEncoding.EncodeToString(data))
	if err != nil || !strings.HasPrefix(res.Ciphertext, "vault:v") {
		return nil, ErrUnavailable
	}
	return []byte(res.Ciphertext), nil
}

func (v *transit) Unwrap(ctx context.Context, key string, binding, wrapped []byte) ([]byte, error) {
	if !centersecret.IsTransitWrap(wrapped) {
		return nil, ErrDenied
	}
	res, err := v.call(ctx, "decrypt", key, binding, "ciphertext", string(wrapped))
	if err != nil {
		return nil, err
	}
	data, err := base64.StdEncoding.DecodeString(res.Plaintext)
	if err != nil || (len(data) != 32 && len(data) != 64) {
		return nil, ErrUnavailable
	}
	return data, nil
}
