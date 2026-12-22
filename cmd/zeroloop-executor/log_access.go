package main

import (
	"context"
	"crypto/ecdh"
	"crypto/hpke"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/akzj/zeroloop/internal/centerkeysvc"
	"golang.org/x/crypto/chacha20poly1305"
)

func logAccess(ctx context.Context, args []string, log io.Writer) int {
	if err := executeLogAccess(ctx, args, os.Stdout, log); err != nil {
		fmt.Fprintln(log, err)
		return 1
	}
	return 0
}

func executeLogAccess(ctx context.Context, args []string, out, log io.Writer) error {
	flags := flag.NewFlagSet("log-access", flag.ContinueOnError)
	flags.SetOutput(log)
	socket := flags.String("socket", "", "Key Service socket")
	ticket := flags.String("ticket", "", "unique approval request identifier")
	keyFile := flags.String("key", "", "local ephemeral private key file")
	job := flags.String("job", "", "job identifier (submit)")
	purpose := flags.String("purpose", "", "why the final output is required (submit)")
	if len(args) == 0 {
		return errors.New("log-access requires submit or collect")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *ticket == "" || *keyFile == "" || flags.NArg() != 0 {
		return errors.New("log-access requires -ticket and -key")
	}
	client, err := centerkeysvc.NewClient(*socket, os.Getenv("ZEROLOOP_KEY_SERVICE_TOKEN"))
	if err != nil {
		return err
	}
	defer client.Close()

	switch args[0] {
	case "submit":
		if *job == "" || *purpose == "" {
			return errors.New("submit requires -job and -purpose")
		}
		private, err := loadRecipient(*keyFile, true)
		if err != nil {
			return err
		}
		return client.Submit(ctx, centerkeysvc.Request{
			JobID: *job, TicketID: *ticket, Purpose: *purpose, Recipient: private.PublicKey().Bytes(),
		})
	case "collect":
		private, err := loadRecipient(*keyFile, false)
		if err != nil {
			return err
		}
		metadata, release, err := client.Collect(ctx, *ticket)
		if err != nil {
			return err
		}
		key, err := hpke.NewDHKEMPrivateKey(private)
		if err != nil {
			return err
		}
		dek, err := hpke.Open(key, hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), centerkeysvc.ReleaseInfo(metadata), release.SealedKey)
		if err != nil {
			return err
		}
		defer clear(dek)
		aead, err := chacha20poly1305.New(dek)
		if err != nil {
			return err
		}
		if len(release.Log.Nonce) != aead.NonceSize() {
			return errors.New("invalid log envelope")
		}
		plain, err := aead.Open(nil, release.Log.Nonce, release.Log.Ciphertext, nil)
		if err != nil {
			return err
		}
		_, err = out.Write(plain)
		return err
	default:
		return errors.New("log-access requires submit or collect")
	}
}

func loadRecipient(path string, create bool) (*ecdh.PrivateKey, error) {
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() != 32 {
			return nil, errors.New("recipient key must be a private X25519 key file")
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		defer clear(raw)
		return ecdh.X25519().NewPrivateKey(raw)
	} else if !create || !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	private, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, err
	}
	raw := private.Bytes()
	defer clear(raw)
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return nil, err
	}
	return private, f.Close()
}
