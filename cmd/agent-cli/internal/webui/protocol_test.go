package webui

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestRequestResponseNotify(t *testing.T) {
	req := Request{ReqID: "r-1", Action: "listItems", Payload: json.RawMessage(`{"limit":50}`)}
	if req.ReqID != "r-1" || req.Action != "listItems" {
		t.Fatalf("Request: %+v", req)
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var round Request
	if err := json.Unmarshal(raw, &round); err != nil {
		t.Fatal(err)
	}
	if round.ReqID != "r-1" || round.Action != "listItems" {
		t.Fatalf("round-trip: %+v", round)
	}

	ok := resOK("r-1", map[string]any{"a": 1})
	if ok.ReqID != "r-1" || !ok.OK || ok.Data == nil || ok.Error != "" {
		t.Fatalf("resOK: %+v", ok)
	}
	raw, err = json.Marshal(ok)
	if err != nil {
		t.Fatal(err)
	}
	var roundOK Response
	if err := json.Unmarshal(raw, &roundOK); err != nil {
		t.Fatal(err)
	}
	if roundOK.ReqID != "r-1" || !roundOK.OK {
		t.Fatalf("round-trip res: %+v", roundOK)
	}

	fail := resErr("r-2", errors.New("boom"))
	if fail.ReqID != "r-2" || fail.OK || fail.Error != "boom" {
		t.Fatalf("resErr: %+v", fail)
	}

	n := notifyMsg("itemUpdated", map[string]any{"id": 1})
	if n.Type != "notify" || n.Event != "itemUpdated" || n.Payload == nil {
		t.Fatalf("notify: %+v", n)
	}
	raw, err = json.Marshal(n)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m["type"] != "notify" || m["event"] != "itemUpdated" {
		t.Fatalf("notify wire: %v", m)
	}
	if _, has := m["reqId"]; has {
		t.Fatalf("notify must not carry reqId: %v", m)
	}
}

func TestNullErrorField(t *testing.T) {
	ok := resOK("r-1", nil)
	raw, err := json.Marshal(ok)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	// When omitted, the field is simply absent on the wire for success.
	if v, present := m["error"]; present && v != nil {
		t.Fatalf("success should not carry error, got %v", m["error"])
	}
}
