package centerprotocol

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const MaxExecIntentChars = 160

func NormalizeExecIntent(intent string) (string, error) {
	intent = strings.TrimSpace(intent)
	if intent == "" {
		return "", errors.New("intent is required")
	}
	if utf8.RuneCountInString(intent) > MaxExecIntentChars {
		return "", fmt.Errorf("intent must be at most %d characters", MaxExecIntentChars)
	}
	if strings.ContainsFunc(intent, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}) {
		return "", errors.New("intent must be a single line")
	}
	return intent, nil
}
