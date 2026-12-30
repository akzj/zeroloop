package compact

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

var (
	ErrNothingToCompact = errors.New("compact: no history blocks to remove")
	ErrIncomplete       = errors.New("compact: model did not return a valid plan")
	ErrLatestUser       = fmt.Errorf("%w: latest user message", ErrIncomplete)
	ErrEmptySummary     = fmt.Errorf("%w: missing summary", ErrIncomplete)
	ErrIntentFormat     = fmt.Errorf("%w: invalid intent JSON", ErrIncomplete)
	ErrPlanFormat       = fmt.Errorf("%w: invalid selection JSON", ErrIncomplete)
	ErrDisallowedID     = fmt.Errorf("%w: ID outside allowed_ids", ErrIncomplete)
	ErrDuplicateID      = fmt.Errorf("%w: duplicate ID", ErrIncomplete)
	ErrMissingCompleter = errors.New("compact: completer is required")
)

// SelectionError reports only bounded numeric or B-prefixed block identifiers. Never echo
// arbitrary model strings into logs, dumps or the next developer instruction.
type SelectionError struct {
	cause      error
	Allowed    int
	Invalid    []string
	Duplicates []string
}

func (e *SelectionError) Error() string { return e.cause.Error() }
func (e *SelectionError) Unwrap() error { return e.cause }

func (e *SelectionError) reject(cause error, id string) {
	if e.cause == nil {
		e.cause = cause
	}
	sample := &e.Invalid
	if cause == ErrDuplicateID {
		sample = &e.Duplicates
	}
	if len(*sample) >= 8 {
		return
	}
	if _, err := strconv.ParseUint(strings.TrimPrefix(id, "B"), 10, 64); err != nil || len(id) > 20 {
		id = "[redacted]"
	}
	*sample = append(*sample, id)
}
