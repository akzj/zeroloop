package main

import (
	"context"
	"crypto/hpke"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/keyservice"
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
	origin := flags.String("url", "", "Center Executor HTTPS origin")
	certFile := flags.String("cert", "", "Executor client certificate PEM")
	tlsKey := flags.String("tls-key", "", "Executor client private key PEM")
	ca := flags.String("ca", "", "Center server CA PEM")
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
	client, cert, base, _, err := executorHTTP(*origin, *certFile, *tlsKey, *ca)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()

	switch args[0] {
	case "submit":
		if *job == "" || *purpose == "" {
			return errors.New("submit requires -job and -purpose")
		}
		private, err := centersecret.LoadKey(*keyFile, true)
		if err != nil {
			return err
		}
		return edgeauth.SignedCall(ctx, client, base, edgeauth.SubmitPath, edgeauth.Submit, cert, keyservice.Request{
			JobID: *job, TicketID: *ticket, Purpose: *purpose, Recipient: private.PublicKey().Bytes(),
		}, &struct{}{})
	case "collect":
		private, err := centersecret.LoadKey(*keyFile, false)
		if err != nil {
			return err
		}
		var result keyservice.Collection
		err = edgeauth.SignedCall(ctx, client, base, edgeauth.CollectPath, edgeauth.Collect, cert, *ticket, &result)
		metadata, release := result.Ticket, result.Release
		if err != nil {
			return err
		}
		if metadata.ID != *ticket {
			return errors.New("approval response refers to a different ticket")
		}
		key, err := hpke.NewDHKEMPrivateKey(private)
		if err != nil {
			return err
		}
		dek, err := hpke.Open(key, hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), keyservice.ReleaseInfo(metadata), release.SealedKey)
		if err != nil {
			return err
		}
		defer clear(dek)
		var plain []byte
		if release.Log.Version == centersecret.EdgeVersion {
			plain, err = centersecret.OpenEdgeData(centersecret.Scope{JobID: metadata.Job.ID, Purpose: centersecret.FinalOutput}, release.Log, dek)
		} else {
			plain, err = centersecret.Decrypt(dek, release.Log)
		}
		if err != nil {
			return err
		}
		_, err = out.Write(plain)
		return err
	default:
		return errors.New("log-access requires submit or collect")
	}
}
