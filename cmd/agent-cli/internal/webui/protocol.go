package webui

import "encoding/json"

// Envelope is the WebSocket wire format. The transport is message-driven;
// the browser correlates req/res by id.
type Envelope struct {
	ID     string          `json:"id,omitempty"`
	Type   string          `json:"type"` // req | res | event
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	OK     *bool           `json:"ok,omitempty"`
	Result any             `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
	Name   string          `json:"name,omitempty"`
	Payload any            `json:"payload,omitempty"`
}

func resOK(id string, result any) Envelope {
	ok := true
	return Envelope{ID: id, Type: "res", OK: &ok, Result: result}
}

func resErr(id string, err error) Envelope {
	ok := false
	msg := "error"
	if err != nil {
		msg = err.Error()
	}
	return Envelope{ID: id, Type: "res", OK: &ok, Error: msg}
}

func eventMsg(name string, payload any) Envelope {
	return Envelope{Type: "event", Name: name, Payload: payload}
}
