package compact

import "errors"

var (
	ErrNothingToCompact = errors.New("compact: nothing to compact after keeping recent turns")
	ErrIncomplete       = errors.New("compact: phase did not return complete text")
	ErrMissingCompleter = errors.New("compact: completer is required")
	ErrMissingEntries   = errors.New("compact: entries are required")
)
