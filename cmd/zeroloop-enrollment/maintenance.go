package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"

	"github.com/akzj/zeroloop/internal/centerenroll"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerstore"
)

func importNodes(c config, source string) error {
	if !filepath.IsAbs(c.Directory) {
		return centerstore.ErrInvalid
	}
	if err := os.MkdirAll(c.Directory, 0700); err != nil {
		return err
	}
	return centerstore.ImportEnrollment(source, filepath.Join(c.Directory, "nodes.json"))
}

func issueExisting(ctx context.Context, c config, csrPath, node string, role centeridentity.Role) ([]byte, error) {
	if !filepath.IsAbs(c.Directory) || !centeridentity.ValidNodeID(node) || (role != centeridentity.Executor && role != centeridentity.Worker) {
		return nil, centerstore.ErrInvalid
	}
	store, err := centerstore.OpenJSON(filepath.Join(c.Directory, "nodes.json"))
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(csrPath)
	if err != nil {
		return nil, err
	}
	if len(raw) > 8192 {
		return nil, centerstore.ErrInvalid
	}
	if block, _ := pem.Decode(raw); block != nil {
		raw = block.Bytes
	}
	csr, err := x509.ParseCertificateRequest(raw)
	if err != nil || csr.CheckSignature() != nil {
		return nil, centerstore.ErrInvalid
	}
	key, ok := csr.PublicKey.(ed25519.PublicKey)
	binding, err := store.Binding(ctx, centeridentity.Node{ID: node, Role: role})
	if err != nil {
		return nil, err
	}
	if !ok || !binding.Enabled || binding.PublicKeyHash != sha256.Sum256(csr.RawSubjectPublicKeyInfo) {
		return nil, centeridentity.ErrDenied
	}
	ca, _, err := centerenroll.LoadLocalCA(c.CA, c.CAKey, c.TrustDomain)
	if err != nil {
		return nil, err
	}
	var cert []byte
	if role == centeridentity.Executor {
		cert, err = ca.IssueExecutor(ctx, centerstore.Executor{ID: node}, key)
	} else {
		cert, err = ca.IssueWorker(ctx, node, key)
	}
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), nil
}
