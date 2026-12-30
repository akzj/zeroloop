package centerprotocol

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

const (
	ToolReadFile = "read_file"
	ToolEditFile = "edit_file"
	// File requests travel inside a signed, sealed Shell job. Older Executors
	// run only this fixed failure command; all variable data is a base64 comment.
	FileJobPrefix = "echo 'File tools require an updated ZeroLoop Executor' >&2; exit 125\n# zeroloop-file-v1:"
)

func IsJobTool(name string) bool {
	return name == ToolExecCommand || name == ToolReadFile || name == ToolEditFile
}

type FileRange struct {
	Path  string `json:"path"`
	Start int    `json:"start_line"`
	End   int    `json:"end_line"`
}

type FileEdit struct {
	Old string  `json:"old_text"`
	New *string `json:"new_text"`
}

type FileRequest struct {
	Ranges  []FileRange `json:"ranges,omitempty"`
	Path    string      `json:"path,omitempty"`
	Version string      `json:"version,omitempty"`
	Edits   []FileEdit  `json:"edits,omitempty"`
}

func validFilePath(path string) bool {
	return path != "" && len(path) <= 4096 && !strings.ContainsRune(path, 0) && utf8.ValidString(path)
}

func (r FileRequest) Validate(tool string) error {
	switch tool {
	case ToolReadFile:
		if len(r.Ranges) < 1 || len(r.Ranges) > 8 || r.Path != "" || r.Version != "" || r.Edits != nil {
			return errors.New("provide 1–8 ranges only")
		}
		for _, span := range r.Ranges {
			if !validFilePath(span.Path) || span.Start < 1 || span.End < span.Start || span.End-span.Start >= 500 {
				return errors.New("each range requires a valid path and 1–500 inclusive lines starting at line 1 or later")
			}
		}
	case ToolEditFile:
		if !validFilePath(r.Path) || len(r.Edits) < 1 || len(r.Edits) > 16 || r.Ranges != nil {
			return errors.New("provide a valid path and 1–16 edits")
		}
		if _, err := hex.DecodeString(r.Version); len(r.Version) != 64 || err != nil {
			return errors.New("provide version from read_file")
		}
		for _, e := range r.Edits {
			if e.Old == "" || e.New == nil || *e.New == e.Old || strings.ContainsRune(e.Old, 0) || strings.ContainsRune(*e.New, 0) || !utf8.ValidString(e.Old) || !utf8.ValidString(*e.New) {
				return errors.New("provide nonempty old_text and different new_text (empty to delete)")
			}
		}
	default:
		return errors.New("unsupported file tool")
	}
	return nil
}

func EncodeFileJob(tool string, r FileRequest) (string, error) {
	if err := r.Validate(tool); err != nil {
		return "", err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	script := FileJobPrefix + tool + ":" + base64.RawStdEncoding.EncodeToString(data)
	return script, ValidateShell(script)
}

func DecodeFileJob(script string) (string, FileRequest, error) {
	var r FileRequest
	body, ok := strings.CutPrefix(script, FileJobPrefix)
	tool, payload, split := strings.Cut(body, ":")
	if !ok || !split || len(script) > MaxShellBytes {
		return "", r, errors.New("invalid file request")
	}
	data, err := base64.RawStdEncoding.DecodeString(payload)
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err != nil || !utf8.Valid(data) || dec.Decode(&r) != nil || dec.Decode(new(any)) != io.EOF {
		return "", r, errors.New("invalid file payload")
	}
	return tool, r, r.Validate(tool)
}
