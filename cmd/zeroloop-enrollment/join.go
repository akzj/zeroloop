package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centerenroll"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
)

type joinConfig struct {
	ReleaseDirectory                                 string
	WaitForWorkerKeys                                bool
	Origin, Center, CenterCA, RenewalCA, ReleaseBase string
	SHA256, Workers                                  map[string]string
}

type joinRequest struct {
	ID, Node, Name, Selected string
	Expires                  time.Time
	Candidates               map[string][]byte
	credentials              centerenroll.Credentials
	certificate              []byte
	issuing                  bool
}
type joinService struct {
	mu       sync.Mutex
	requests map[string]*joinRequest
	cfg      joinConfig
	bundle   enrollmentprotocol.JoinBundle
	issuer   centerenroll.Issuer
}

var originPattern = regexp.MustCompile(`^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?$`)
var namePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

func publicPEM(pub ed25519.PublicKey) []byte {
	der, _ := x509.MarshalPKIXPublicKey(pub)
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}
func publicCA(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []byte
	for len(strings.TrimSpace(string(raw))) > 0 {
		b, rest := pem.Decode(raw)
		if b == nil || b.Type != "CERTIFICATE" {
			return nil, errors.New("expected public CA certificates")
		}
		cert, err := x509.ParseCertificate(b.Bytes)
		if err != nil || !cert.IsCA {
			return nil, errors.New("invalid public CA")
		}
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})...)
		raw = rest
	}
	if len(out) == 0 {
		return nil, errors.New("missing CA")
	}
	return out, nil
}
func newJoin(c config, issuer centerenroll.Issuer, root ed25519.PublicKey) (*joinService, error) {
	if c.Join == nil {
		return nil, nil
	}
	cfg := *c.Join
	if !originPattern.MatchString(cfg.Origin) || !originPattern.MatchString(cfg.Center) || !regexp.MustCompile(`^https://[a-zA-Z0-9.-]+(:[0-9]+)?(/[a-zA-Z0-9._-]+)*$`).MatchString(cfg.ReleaseBase) || len(cfg.SHA256) == 0 || len(cfg.Workers) == 0 {
		return nil, errors.New("invalid Join configuration")
	}
	platform := regexp.MustCompile(`^(linux|darwin)-(amd64|arm64)$`)
	digest := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for p, h := range cfg.SHA256 {
		if !platform.MatchString(p) || !digest.MatchString(h) {
			return nil, errors.New("invalid platform or release checksum")
		}
	}
	b := enrollmentprotocol.JoinBundle{Center: cfg.Center, BindingRoot: publicPEM(root), Workers: map[string][]byte{}}
	if cfg.ReleaseDirectory != "" {
		if !filepath.IsAbs(cfg.ReleaseDirectory) || cfg.ReleaseBase != cfg.Origin+"/releases" {
			return nil, errors.New("invalid local release directory or base")
		}
		for p, h := range cfg.SHA256 {
			f, err := os.Open(filepath.Join(cfg.ReleaseDirectory, "zeroloop-executor-"+p))
			if err != nil {
				return nil, err
			}
			sum := sha256.New()
			_, err = io.Copy(sum, f)
			f.Close()
			if err != nil || fmt.Sprintf("%x", sum.Sum(nil)) != h {
				return nil, errors.New("local Executor release checksum mismatch")
			}
		}
	}
	for id, path := range cfg.Workers {
		key, err := edgeauth.LoadPublic(path)
		if cfg.WaitForWorkerKeys && errors.Is(err, os.ErrNotExist) && centeridentity.ValidNodeID(id) {
			continue
		}
		if err != nil || !centeridentity.ValidNodeID(id) {
			return nil, errors.New("invalid Worker public key")
		}
		b.Workers[id] = publicPEM(key)
	}
	for dst, path := range map[*[]byte]string{&b.CenterCA: cfg.CenterCA, &b.RenewalCA: cfg.RenewalCA, &b.NodeCA: c.CA} {
		ca, err := publicCA(path)
		if err != nil {
			return nil, err
		}
		*dst = ca
	}
	return &joinService{cfg: cfg, issuer: issuer, bundle: b, requests: map[string]*joinRequest{}}, nil
}
func (j *joinService) prune() {
	for id, r := range j.requests {
		if !time.Now().Before(r.Expires) && !r.issuing {
			delete(j.requests, id)
		}
	}
}
func (j *joinService) create(name string) (string, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.prune()
	if !namePattern.MatchString(name) || len(j.requests) >= 128 {
		return "", errors.New("invalid name or too many requests")
	}
	// The first dev Worker is enrolled after the API starts. Pin its public
	// key before creating any install command, never after approval.
	for worker, path := range j.cfg.Workers {
		if j.bundle.Workers[worker] != nil {
			continue
		}
		key, err := edgeauth.LoadPublic(path)
		if err != nil {
			return "", errors.New("Worker public key not ready")
		}
		j.bundle.Workers[worker] = publicPEM(key)
	}
	id := rand.Text()
	j.requests[id] = &joinRequest{ID: id, Node: "exec-" + strings.ToLower(rand.Text()), Name: name, Expires: time.Now().Add(5 * time.Minute), Candidates: map[string][]byte{}}
	return id, nil
}

type joinView struct {
	ID, Name, Node, Command, Selected string
	Fingerprints                      []string
	Issued                            bool
	Expires                           time.Time
}

func (j *joinService) views() []joinView {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.prune()
	var out []joinView
	for _, r := range j.requests {
		v := joinView{ID: r.ID, Name: r.Name, Node: r.Node, Selected: r.Selected, Issued: len(r.certificate) > 0, Expires: r.Expires.UTC().Truncate(time.Second)}
		if r.Selected == "" {
			v.Command = "curl -fsSL " + j.cfg.Origin + "/zeroloop/v1/" + r.ID + "/install.sh | sh"
		}
		for fp := range r.Candidates {
			if r.Selected == "" || fp == r.Selected {
				v.Fingerprints = append(v.Fingerprints, fp)
			}
		}
		out = append(out, v)
	}
	return out
}
func (j *joinService) approve(ctx context.Context, id, fp, actor string) error {
	j.mu.Lock()
	j.prune()
	r := j.requests[id]
	if r == nil || r.issuing || r.Candidates[fp] == nil || len(r.certificate) > 0 || (r.Selected != "" && r.Selected != fp) {
		j.mu.Unlock()
		return errors.New("invalid approval")
	}
	r.issuing = true
	r.Selected = fp
	csr := r.Candidates[fp]
	creds := r.credentials
	j.mu.Unlock()
	var err error
	var cert []byte
	if creds.ID == "" {
		creds, err = j.issuer.Enrollment.Create(ctx, actor, enrollmentprotocol.InvitationSpec{ExecutorID: r.Node, Name: r.Name, ExpiresAt: r.Expires})
	}
	if err == nil {
		cert, err = j.issuer.Issue(ctx, creds, csr)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	r.issuing = false
	r.credentials = creds
	if err == nil {
		r.certificate = cert
		r.credentials = centerenroll.Credentials{}
		r.Expires = time.Now().Add(5 * time.Minute)
	}
	return err
}
func (j *joinService) routes(fallback http.Handler) http.Handler {
	if j == nil {
		return fallback
	}
	m := http.NewServeMux()
	m.Handle("/", fallback)
	if j.cfg.ReleaseDirectory != "" {
		for platform := range j.cfg.SHA256 {
			name := "zeroloop-executor-" + platform
			m.HandleFunc("GET /releases/"+name, func(w http.ResponseWriter, r *http.Request) {
				if r.TLS == nil {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("Content-Type", "application/octet-stream")
				http.ServeFile(w, r, filepath.Join(j.cfg.ReleaseDirectory, name))
			})
		}
	}
	m.HandleFunc("GET /zeroloop/v1/{id}/install.sh", j.handle)
	m.HandleFunc("POST /zeroloop/v1/{id}/join", j.handle)
	return m
}
func (j *joinService) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.TLS == nil || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	id := r.PathValue("id")
	j.mu.Lock()
	j.prune()
	req := j.requests[id]
	j.mu.Unlock()
	if req == nil {
		http.NotFound(w, r)
		return
	}
	if r.Method != "POST" {
		j.mu.Lock()
		used := req.Selected != ""
		j.mu.Unlock()
		if used {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, j.script(id))
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	csr, e := x509.ParseCertificateRequest(raw)
	if err != nil || e != nil || csr.PublicKeyAlgorithm != x509.Ed25519 || csr.CheckSignature() != nil {
		http.Error(w, "invalid CSR", 400)
		return
	}
	fp := enrollmentprotocol.JoinFingerprint(csr.RawSubjectPublicKeyInfo)
	j.mu.Lock()
	defer j.mu.Unlock()
	if !time.Now().Before(req.Expires) || req.Selected != "" && req.Selected != fp {
		w.WriteHeader(403)
		return
	}
	if req.Candidates[fp] == nil {
		if len(req.Candidates) >= 8 {
			w.WriteHeader(429)
			return
		}
		req.Candidates[fp] = raw
	}
	if len(req.certificate) == 0 {
		w.WriteHeader(202)
		return
	}
	b := j.bundle
	b.Certificate = req.certificate
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(b)
}
func (j *joinService) script(id string) string {
	var cases strings.Builder
	for platform, hash := range j.cfg.SHA256 {
		fmt.Fprintf(&cases, "  %s) hash=%s ;;\n", platform, hash)
	}
	return `#!/bin/sh
set -eu
install_executor() {
 umask 077
 [ "$(id -u)" != 0 ] || { echo 'Run as a dedicated non-root user.' >&2; exit 1; }
 case $(uname -s) in Linux) os=linux;; Darwin) os=darwin;; *) exit 1;; esac
 case $(uname -m) in x86_64|amd64) arch=amd64;; arm64|aarch64) arch=arm64;; *) exit 1;; esac
 platform=$os-$arch
 case "$platform" in
` + cases.String() + `  *) echo 'No verified release for this platform.' >&2; exit 1;;
 esac
 dir="${HOME:?}/.zeroloop-executor"
 if [ ! -d "$dir" ]; then mkdir "$dir"; fi
 [ ! -L "$dir" ] && [ ! -e "$dir/certificate.pem" ] || { echo 'Existing installation: refusing to replace identity.' >&2; exit 1; }
 tmp=$(mktemp "$dir/.download.XXXXXX")
 trap 'rm -f "$tmp"' EXIT
 curl -fsS --proto '=https' '` + j.cfg.ReleaseBase + `/zeroloop-executor-'"$platform" -o "$tmp"
 if command -v sha256sum >/dev/null; then actual=$(sha256sum "$tmp"); else actual=$(shasum -a 256 "$tmp"); fi
 [ "${actual%% *}" = "$hash" ] || { echo 'Release verification failed.' >&2; exit 1; }
 chmod 700 "$tmp"
 mv "$tmp" "$dir/zeroloop-executor"
 exec "$dir/zeroloop-executor" join '` + j.cfg.Origin + `/zeroloop/v1/` + id + `'
}
install_executor
`
}
