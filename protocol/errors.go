package protocol

import "errors"

var (
	ErrClosed        = errors.New("engine is closed")
	ErrNotFound      = errors.New("resource not found")
	ErrExists        = errors.New("resource already exists")
	ErrInvalid       = errors.New("invalid argument")
	ErrInvalidState  = errors.New("invalid agent state")
	ErrConflict      = errors.New("conflicting event or checkpoint")
	ErrModelProtocol = errors.New("invalid model response")
)
