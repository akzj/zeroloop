package compact

import "errors"

var (
	ErrNothingToCompact = errors.New("compact: no history blocks can be replaced by a summary")
	ErrIncomplete       = errors.New("compact: phase did not return complete text")
	ErrMissingCompleter = errors.New("compact: completer is required")
	ErrMissingEntries   = errors.New("compact: entries are required")
)
