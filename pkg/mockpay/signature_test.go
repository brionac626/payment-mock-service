package mockpay

import (
	"testing"
	"time"
)

func TestSignAndVerifySignature(t *testing.T) {
	secret := "test-webhook-secret"
	body := []byte(`{"eventId":"evt_123","eventType":"payment.succeeded"}`)
	now := time.Unix(1798500000, 0)

	sig := SignPayload(secret, now, body)

	if err := VerifySignature(secret, sig, body, now.Add(30*time.Second), 5*time.Minute); err != nil {
		t.Fatalf("expected valid signature, got error: %v", err)
	}
	if err := VerifySignature(secret, sig, []byte(`{"eventId":"tampered"}`), now, 5*time.Minute); err == nil {
		t.Fatal("expected tampered body to fail verification")
	}
	if err := VerifySignature("wrong-secret", sig, body, now, 5*time.Minute); err == nil {
		t.Fatal("expected wrong secret to fail verification")
	}
	if err := VerifySignature(secret, sig, body, now.Add(10*time.Minute), 5*time.Minute); err == nil {
		t.Fatal("expected expired timestamp to fail verification")
	}
	if err := VerifySignature(secret, "bad-format", body, now, 5*time.Minute); err == nil {
		t.Fatal("expected malformed header to fail verification")
	}
}
