// Package intent manages an agent's optional, private notes about purpose.
// Focus has no effect on scheduling, authorization, or completion.
package intent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/akzj/zeroloop/internal/centerprotocol"
)

const (
	Set      = "intent_set"
	Get      = "intent_get"
	Clear    = "intent_clear"
	MaxNodes = 16
	MaxText  = 240
)

func IsTool(name string) bool { return name == Set || name == Get || name == Clear }

type Node struct {
	ID      string `json:"id"`
	Parent  string `json:"parent_id,omitempty"`
	Purpose string `json:"purpose"`
	Reason  string `json:"reason,omitempty"`
}

type State struct {
	Focus string `json:"focus,omitempty"`
	Nodes []Node `json:"nodes,omitempty"`
}

type View struct {
	Focus string `json:"focus,omitempty"`
	Path  []Node `json:"path"`
	Nodes []Node `json:"nodes,omitempty"`
}

func (s State) index(id string) int {
	return slices.IndexFunc(s.Nodes, func(n Node) bool { return n.ID == id })
}

func (s State) path(id string) ([]Node, error) {
	path := []Node{}
	for id != "" {
		i := s.index(id)
		if i < 0 || len(path) >= len(s.Nodes) {
			return nil, errors.New("unknown intent or invalid parent chain")
		}
		n := s.Nodes[i]
		path = append(path, n)
		id = n.Parent
	}
	slices.Reverse(path)
	return path, nil
}

func decode(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) || d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		return errors.New("invalid intent arguments")
	}
	return nil
}

// Apply uses the stable delivery sequence as the new ID. A null ID creates
// a node; an existing ID replaces its text and parent and selects it.
func (s State) Apply(name, delivery string, raw []byte) (State, View, error) {
	original := s
	var view View
	var target string
	switch name {
	case Set:
		var q struct {
			Node
			Intent string `json:"intent"`
		}
		if err := decode(raw, &q); err != nil {
			return s, view, err
		}
		if _, err := centerprotocol.NormalizeExecIntent(q.Intent); err != nil {
			return s, view, err
		}
		n := q.Node
		n.Purpose = strings.TrimSpace(n.Purpose)
		n.Reason = strings.TrimSpace(n.Reason)
		if n.Purpose == "" || utf8.RuneCountInString(n.Purpose) > MaxText || utf8.RuneCountInString(n.Reason) > MaxText {
			return s, view, fmt.Errorf("purpose is required; purpose and reason are limited to %d characters each", MaxText)
		}
		s.Nodes = slices.Clone(s.Nodes)
		if n.ID == "" {
			if len(s.Nodes) >= MaxNodes {
				return s, view, fmt.Errorf("at most %d active intents", MaxNodes)
			}
			n.ID = "i" + delivery
			if s.index(n.ID) >= 0 {
				return s, view, errors.New("duplicate intent ID")
			}
			s.Nodes = append(s.Nodes, n)
		} else {
			i := s.index(n.ID)
			if i < 0 {
				return s, view, errors.New("unknown intent")
			}
			s.Nodes[i] = n
		}
		s.Focus = n.ID
	case Get, Clear:
		var q struct {
			ID     string `json:"id"`
			Intent string `json:"intent"`
		}
		if err := decode(raw, &q); err != nil {
			return s, view, err
		}
		if _, err := centerprotocol.NormalizeExecIntent(q.Intent); err != nil {
			return s, view, err
		}
		if name == Get {
			target = q.ID
			if target == "" {
				view.Nodes = s.Nodes
			}
		} else {
			i := s.index(q.ID)
			if i < 0 {
				return s, view, errors.New("unknown intent")
			}
			for _, n := range s.Nodes {
				if n.Parent == q.ID {
					return s, view, errors.New("clear or reparent children first")
				}
			}
			if s.Focus == q.ID {
				s.Focus = s.Nodes[i].Parent
			}
			s.Nodes = slices.Delete(slices.Clone(s.Nodes), i, i+1)
		}
	default:
		return s, view, errors.New("unknown intent operation")
	}
	view.Focus = s.Focus
	if target == "" {
		target = s.Focus
	}
	path, err := s.path(target)
	if err != nil {
		return original, View{}, err
	}
	view.Path = path
	return s, view, nil
}

// Snapshot is frozen at compaction. Subsequent tool results supersede it.
func (s State) Snapshot() string {
	if len(s.Nodes) == 0 {
		return ""
	}
	data, _ := json.Marshal(s)
	return "Previously recorded intentions at compaction (historical notes only, no authorization). Later intent changes take precedence.\n" + string(data)
}
