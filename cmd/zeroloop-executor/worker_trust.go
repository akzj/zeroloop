package main

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centertask"
	"github.com/akzj/zeroloop/internal/servicehttp"
)

type workerTrustConfig struct {
	WorkerID      string `json:"worker_id"`
	SignPublicKey string `json:"sign_public_key"`
	SealMasterEnv string `json:"seal_master_env"`
	SealRecipient string `json:"seal_recipient"`
}

type trustedWorker struct {
	signKey   ed25519.PublicKey
	master    []byte
	recipient [32]byte
}

type workerTrust map[string]trustedWorker

func loadWorkerTrust(path string) (workerTrust, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var config struct {
		Workers []workerTrustConfig `json:"workers"`
	}
	if err := servicehttp.Decode(f, 1<<20, &config); err != nil {
		return nil, fmt.Errorf("worker trust configuration: %w", err)
	}
	if len(config.Workers) == 0 {
		return nil, errors.New("worker trust configuration requires at least one Worker")
	}
	trust := make(workerTrust, len(config.Workers))
	for _, entry := range config.Workers {
		if !centeridentity.ValidNodeID(entry.WorkerID) || entry.SignPublicKey == "" {
			return nil, errors.New("worker trust entry requires a valid worker_id and sign_public_key")
		}
		if _, exists := trust[entry.WorkerID]; exists {
			return nil, fmt.Errorf("duplicate Worker %q in trust configuration", entry.WorkerID)
		}
		keyPath := entry.SignPublicKey
		if !filepath.IsAbs(keyPath) {
			keyPath = filepath.Join(filepath.Dir(path), keyPath)
		}
		pub, err := loadWorkerPub(keyPath)
		if err != nil {
			return nil, fmt.Errorf("Worker %q signing key: %w", entry.WorkerID, err)
		}
		master := []byte(os.Getenv(entry.SealMasterEnv))
		recipient, err := hex.DecodeString(entry.SealRecipient)
		if err != nil || len(recipient) != 32 || len(master) < 32 {
			return nil, fmt.Errorf("Worker %q requires a seal_master_env containing at least 32 bytes and a 32-byte hex seal_recipient", entry.WorkerID)
		}
		worker := trustedWorker{signKey: pub, master: master}
		copy(worker.recipient[:], recipient)
		trust[entry.WorkerID] = worker
	}
	return trust, nil
}

func (trust workerTrust) verify(executorID string, p centertask.Payload, sig []byte, now time.Time) error {
	worker, ok := trust[p.WorkerID]
	if !ok || p.TargetID != executorID {
		return centertask.ErrInvalid
	}
	return centertask.Verify(worker.signKey, p, sig, now, nil)
}

func loadWorkerPub(path string) (ed25519.PublicKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "PUBLIC KEY" {
		return nil, errors.New("Worker public key PEM required")
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	ed, ok := pub.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("Worker public key must be Ed25519")
	}
	return ed, nil
}
