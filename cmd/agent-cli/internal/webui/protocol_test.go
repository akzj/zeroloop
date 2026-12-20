package webui

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestEnvelopeReqResEvent(t *testing.T) {
	ok := resOK("1", map[string]any{"a": 1})
	if ok.Type != "res" || ok.ID != "1" || ok.OK == nil || !*ok.OK {
		t.Fatalf("resOK: %+v", ok)
	}
	raw, err := json.Marshal(ok)
	if err != nil {
		t.Fatal(err)
	}
	var round Envelope
	if err := json.Unmarshal(raw, &round); err != nil {
		t.Fatal(err)
	}
	if round.Type != "res" || round.ID != "1" {
		t.Fatalf("round-trip: %+v", round)
	}

	fail := resErr("2", errors.New("boom"))
	if fail.OK == nil || *fail.OK || fail.Error != "boom" {
		t.Fatalf("resErr: %+v", fail)
	}

	ev := eventMsg("tool", map[string]string{"name": "run_bash"})
	if ev.Type != "event" || ev.Name != "tool" || ev.ID != "" {
		t.Fatalf("event: %+v", ev)
	}
}
