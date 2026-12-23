package centerprotocol

import (
	"strings"
	"testing"
)

func TestValidateShellUsesDecodedBytes(t *testing.T) {
	atLimit := strings.Repeat("é", MaxShellBytes/len("é"))
	if err := ValidateShell(atLimit); err != nil {
		t.Fatal(err)
	}
	if err := ValidateShell(atLimit + "x"); err == nil {
		t.Fatal("accepted a script one byte over the limit")
	}
	if err := ValidateShell(" \n\t"); err == nil {
		t.Fatal("accepted a blank script")
	}
}
