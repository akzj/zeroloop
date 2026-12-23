package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"

	"github.com/akzj/zeroloop/internal/centerenroll"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
	storeimpl "github.com/akzj/zeroloop/internal/store"
)

func importNodes(c config, source string) error {
	if !filepath.IsAbs(c.Directory) {
		return enrollmentprotocol.ErrInvalid
	}
	if err := os.MkdirAll(c.Directory, 0700); err != nil {
		return err
	}
	nodes, err := storeimpl.ReadEnrollmentBindings(source)
	if err != nil {
		return err
	}
	return centerenroll.ImportRegistry(filepath.Join(c.Directory, "registry.json"), nodes)
}

func openRegistry(dir string) (*centerenroll.JSONRegistry, error) {
	path := filepath.Join(dir, "registry.json")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		if _, legacyErr := os.Lstat(filepath.Join(dir, "nodes.json")); !errors.Is(legacyErr, os.ErrNotExist) {
			return nil, errors.New("legacy nodes.json exists; run -import-registry with the offline snapshot")
		}
	}
	return centerenroll.OpenRegistry(path)
}

func issueExisting(ctx context.Context, c config, csrPath, node string, role centeridentity.Role) ([]byte, error) {
	if !filepath.IsAbs(c.Directory) || !centeridentity.ValidNodeID(node) || (role != centeridentity.Executor && role != centeridentity.Worker) {
		return nil, enrollmentprotocol.ErrInvalid
	}
	store, err := openRegistry(c.Directory)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(csrPath)
	if err != nil {
		return nil, err
	}
	if len(raw) > 8192 {
		return nil, enrollmentprotocol.ErrInvalid
	}
	if block, _ := pem.Decode(raw); block != nil {
		raw = block.Bytes
	}
	csr, err := x509.ParseCertificateRequest(raw)
	if err != nil || csr.CheckSignature() != nil {
		return nil, enrollmentprotocol.ErrInvalid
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
		cert, err = ca.IssueExecutor(ctx, enrollmentprotocol.Executor{ID: node}, key)
	} else {
		cert, err = ca.IssueWorker(ctx, node, key)
	}
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), nil
}
