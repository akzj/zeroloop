package centertask

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"
	"time"
)

func TestEnvelopeRoundTrip(t *testing.T) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p := Payload{
		WorkerID: "worker-a", Purpose: "uptime", Version: "v1", ContentHash: HashContent([]byte("uptime")),
		Permission: "uptime", TargetID: "node-a", JobID: "job-1",
		ExpiresAt: time.Now().Add(time.Minute).UTC().Truncate(time.Second),
	}
	sig, err := Sign(key, p)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := MarshalEnvelope(NewEnvelope(p, sig))
	if err != nil {
		t.Fatal(err)
	}
	got, err := UnmarshalEnvelope(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got.Payload() != p || string(got.Signature) != string(sig) {
		t.Fatalf("round trip: %+v", got)
	}
}
