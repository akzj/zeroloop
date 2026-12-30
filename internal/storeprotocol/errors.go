package storeprotocol

import (
	"errors"
	"net/http"

	"github.com/akzj/zeroloop/internal/centerprotocol"
)

var ErrExecutorOffline = errors.New("executor offline")
var ErrExecutorBusy = errors.New("executor at capacity")
var ErrJobBudget = errors.New("workspace job limit reached")

var codes = []struct {
	Err    error
	Code   string
	Status int
}{
	{ErrInvalid, "invalid", http.StatusBadRequest},
	{ErrFenced, "fenced", http.StatusForbidden},
	{ErrNotFound, "not_found", http.StatusNotFound},
	{ErrExecutorOffline, "executor_offline", http.StatusFailedDependency},
	{ErrExecutorBusy, "executor_busy", http.StatusTooManyRequests},
	{ErrJobBudget, "job_budget", http.StatusTooManyRequests},
	{ErrConflict, "conflict", http.StatusConflict},
	{ErrUnavailable, "unavailable", http.StatusServiceUnavailable},
}

type Failure struct {
	Code string `json:"code"`
}

// Event queries expose domain errors to callers while preserving the
// existing Store failure codes on the wire.
var agentErrors = []struct{ store, domain error }{
	{ErrInvalid, centerprotocol.ErrAgentEventsInvalid},
	{ErrNotFound, centerprotocol.ErrAgentEventsNotFound},
	{ErrConflict, centerprotocol.ErrAgentEventsCursor},
}

func FailureFor(err error) (int, Failure) {
	for _, pair := range agentErrors {
		if errors.Is(err, pair.domain) {
			err = pair.store
			break
		}
	}
	for _, c := range codes {
		if errors.Is(err, c.Err) {
			return c.Status, Failure{Code: c.Code}
		}
	}
	return http.StatusServiceUnavailable, Failure{Code: "unavailable"}
}

func (f Failure) ErrorForStatus(status int) error {
	for _, c := range codes {
		if c.Status == status && c.Code == f.Code {
			return c.Err
		}
	}
	return ErrUnavailable
}

// AgentEventsError adapts a Store error to the AgentEventSource contract.
func AgentEventsError(err error) error {
	for _, pair := range agentErrors {
		if errors.Is(err, pair.store) {
			return pair.domain
		}
	}
	return err
}
