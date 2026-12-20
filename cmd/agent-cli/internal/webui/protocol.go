package webui

import "encoding/json"

// Request is a client → server packet on the WebSocket.
// {"reqId":"r-xxx","action":"listItems","payload":{...}}
type Request struct {
	ReqID   string          `json:"reqId"`
	Action  string          `json:"action"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// Response is a server → client answer correlated by reqId.
// {"reqId":"r-xxx","ok":true,"data":{...},"error":null}
type Response struct {
	ReqID string `json:"reqId"`
	OK    bool   `json:"ok"`
	Data  any    `json:"data,omitempty"`
	Error string `json:"error,omitempty"`
}

// Notify is a server → client push without reqId.
// {"type":"notify","event":"itemUpdated","payload":{...}}
type Notify struct {
	Type    string `json:"type"`
	Event   string `json:"event"`
	Payload any    `json:"payload,omitempty"`
}

func resOK(reqID string, data any) Response {
	return Response{ReqID: reqID, OK: true, Data: data}
}

func resErr(reqID string, err error) Response {
	msg := "error"
	if err != nil {
		msg = err.Error()
	}
	return Response{ReqID: reqID, OK: false, Error: msg}
}

func notifyMsg(event string, payload any) Notify {
	return Notify{Type: "notify", Event: event, Payload: payload}
}
