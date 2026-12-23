package centerprotocol

import (
	"fmt"
	"strings"
)

const MaxShellBytes = 128 << 10

// ValidateShell limits the script's decoded bytes, including any here-document.
func ValidateShell(script string) error {
	if len(script) > MaxShellBytes {
		return fmt.Errorf("shell script exceeds %d bytes", MaxShellBytes)
	}
	if strings.TrimSpace(script) == "" {
		return fmt.Errorf("shell script is empty")
	}
	return nil
}
