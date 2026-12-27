package compact

import (
	"errors"
	"fmt"
)

var (
	ErrNothingToCompact = errors.New("compact: no history blocks to remove")
	ErrIncomplete       = errors.New("compact: model did not return a valid plan")
	ErrPlanFormat       = fmt.Errorf("%w: invalid selection JSON", ErrIncomplete)
	ErrDisallowedID     = fmt.Errorf("%w: ID outside allowed_ids", ErrIncomplete)
	ErrDuplicateID      = fmt.Errorf("%w: duplicate ID", ErrIncomplete)
	ErrMissingCompleter = errors.New("compact: completer is required")
)
