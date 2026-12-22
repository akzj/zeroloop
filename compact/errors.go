package compact

import "errors"

var (
	ErrNothingToCompact = errors.New("compact: no history blocks to remove")
	ErrIncomplete       = errors.New("compact: model did not return a valid plan")
	ErrMissingCompleter = errors.New("compact: completer is required")
)
