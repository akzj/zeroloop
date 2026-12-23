package storeprotocol

import (
	"errors"
	"net/http"
)

var codes = []struct {
	Err    error
	Code   string
	Status int
}{
	{ErrInvalid, "invalid", http.StatusBadRequest},
	{ErrFenced, "fenced", http.StatusForbidden},
	{ErrNotFound, "not_found", http.StatusNotFound},
	{ErrConflict, "conflict", http.StatusConflict},
	{ErrUnavailable, "unavailable", http.StatusServiceUnavailable},
}

type Failure struct {
	Code string `json:"code"`
}

func FailureFor(err error) (int, Failure) {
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
