package centerprotocol

import (
	"slices"
	"strings"
	"testing"
)

func TestFileJobValidation(t *testing.T) {
	version := strings.Repeat("0", 64)
	empty := ""
	validRange := FileRange{Path: "text", Start: 1, End: 2}
	validEdit := FileEdit{Old: "a", New: &empty}
	for _, r := range []FileRequest{
		{}, {Ranges: []FileRange{{Start: 1, End: 2}}}, {Ranges: []FileRange{{Path: "text", End: 1}}}, {Ranges: []FileRange{{Path: "text", Start: 1, End: 501}}},
		{Ranges: []FileRange{validRange}, Edits: []FileEdit{validEdit}},
		{Ranges: []FileRange{validRange}, Path: "text", Version: version, Edits: []FileEdit{validEdit}},
		{Path: "text", Version: version, Edits: []FileEdit{{Old: "a"}}},
		{Path: "text", Version: version, Edits: []FileEdit{{New: &empty}}},
		{Path: "text", Version: "wrong", Edits: []FileEdit{validEdit}},
		{Ranges: slices.Repeat([]FileRange{validRange}, 9)},
		{Path: "text", Version: version, Edits: slices.Repeat([]FileEdit{validEdit}, 17)},
	} {
		for _, tool := range []string{ToolReadFile, ToolEditFile} {
			if _, err := EncodeFileJob(tool, r); err == nil {
				t.Fatalf("accepted %+v for %s", r, tool)
			}
		}
	}
	r := FileRequest{Path: "text", Version: version, Edits: []FileEdit{validEdit}}
	input, err := EncodeFileJob(ToolEditFile, r)
	if err != nil {
		t.Fatal(err)
	}
	tool, decoded, err := DecodeFileJob(input)
	if err != nil || tool != ToolEditFile || decoded.Edits[0].New == nil || *decoded.Edits[0].New != "" {
		t.Fatal(tool, decoded, err)
	}
	for _, bad := range []string{input + "!", strings.Replace(input, ToolEditFile, ToolReadFile, 1), FileJobPrefix + "other:e30", "pwd"} {
		if _, _, err := DecodeFileJob(bad); err == nil {
			t.Fatal("accepted malformed job")
		}
	}
}
