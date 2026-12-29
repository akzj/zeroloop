package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/akzj/zeroloop/internal/centerprotocol"

	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/executor/centerexecutor"
	"github.com/akzj/zeroloop/internal/jsonfile"
)

var validJobID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,122}$`)

type uploadError struct{ status int }

func (e uploadError) Error() string { return fmt.Sprintf("upload logs: HTTP %d", e.status) }

type resultOutbox struct {
	client      *http.Client
	origin, dir string
}

type pendingResult struct {
	Offer     centerexecutor.Offer
	Code      int
	Cancelled bool
	TimedOut  bool
	Envelope  centersecret.Envelope
}

func (o resultOutbox) save(offer centerexecutor.Offer, code int, cancelled, timedOut bool, env centersecret.Envelope) error {
	if !validJobID.MatchString(offer.JobID) {
		return errors.New("invalid Job identifier")
	}
	return jsonfile.Write(filepath.Join(o.dir, offer.JobID+".json"), pendingResult{offer, code, cancelled, timedOut, env})
}

func (o resultOutbox) recover(ctx context.Context, report func(centerexecutor.Offer, centerprotocol.Result) error) error {
	entries, err := os.ReadDir(o.dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(o.dir, entry.Name())
		var result pendingResult
		if err := jsonfile.Read(path, &result); err != nil {
			return err
		}
		if !validJobID.MatchString(result.Offer.JobID) || filepath.Base(path) != result.Offer.JobID+".json" {
			return errors.New("invalid pending result")
		}
		ref, err := uploadSealedLogs(ctx, o.client, o.origin, result.Offer.JobID, result.Envelope)
		if err == nil {
			err = report(result.Offer, centerprotocol.Result{ExitCode: result.Code, LogsRef: ref, TimedOut: result.TimedOut, Cancelled: result.Cancelled})
		}
		var upload uploadError
		if errors.Is(err, centerexecutor.ErrResultConflict) || errors.As(err, &upload) && upload.status == http.StatusConflict {
			if renameErr := os.Rename(path, path+".conflict"); renameErr != nil {
				return errors.Join(err, renameErr)
			}
			return errors.Join(err, jsonfile.SyncDir(o.dir))
		}
		if err != nil {
			return err
		}
		if err := o.ack(result.Offer); err != nil {
			return err
		}
	}
	return nil
}

func (o resultOutbox) ack(offer centerexecutor.Offer) error {
	if !validJobID.MatchString(offer.JobID) {
		return errors.New("invalid Job identifier")
	}
	err := os.Remove(filepath.Join(o.dir, offer.JobID+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return jsonfile.SyncDir(o.dir)
}
