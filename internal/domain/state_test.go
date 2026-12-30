package domain

import "testing"

func TestValidateTransition(t *testing.T) {
	valid := []struct {
		from SessionStatus
		to   SessionStatus
	}{
		{StatusPending, StatusAwaitingAction},
		{StatusPending, StatusAuthorized},
		{StatusPending, StatusSucceeded},
		{StatusPending, StatusFailed},
		{StatusPending, StatusExpired},
		{StatusAwaitingAction, StatusSucceeded},
		{StatusAwaitingAction, StatusExpired},
		{StatusAwaitingAction, StatusFailed},
		{StatusAuthorized, StatusSucceeded},
		{StatusAuthorized, StatusVoided},
		{StatusAuthorized, StatusExpired},
		{StatusSucceeded, StatusPartiallyRefunded},
		{StatusSucceeded, StatusRefunded},
		{StatusPartiallyRefunded, StatusPartiallyRefunded},
		{StatusPartiallyRefunded, StatusRefunded},
	}
	for _, tc := range valid {
		if err := ValidateTransition(tc.from, tc.to); err != nil {
			t.Errorf("expected transition %s -> %s to be valid, got %v", tc.from, tc.to, err)
		}
	}

	invalid := []struct {
		from SessionStatus
		to   SessionStatus
	}{
		{StatusPending, StatusRefunded},
		{StatusPending, StatusVoided},
		{StatusPending, StatusPartiallyRefunded},
		{StatusFailed, StatusSucceeded},
		{StatusExpired, StatusSucceeded},
		{StatusVoided, StatusSucceeded},
		{StatusRefunded, StatusPartiallyRefunded},
		{StatusSucceeded, StatusFailed},
		{StatusSucceeded, StatusVoided},
		{StatusAuthorized, StatusRefunded},
	}
	for _, tc := range invalid {
		if err := ValidateTransition(tc.from, tc.to); err == nil {
			t.Errorf("expected transition %s -> %s to be invalid", tc.from, tc.to)
		}
	}
}

func TestCanRefund(t *testing.T) {
	if !CanRefund(StatusSucceeded) || !CanRefund(StatusPartiallyRefunded) {
		t.Fatal("expected SUCCEEDED and PARTIALLY_REFUNDED to be refundable")
	}
	for _, st := range []SessionStatus{StatusPending, StatusAwaitingAction, StatusAuthorized, StatusFailed, StatusExpired, StatusVoided, StatusRefunded} {
		if CanRefund(st) {
			t.Fatalf("expected %s not to be refundable", st)
		}
	}
}

func TestValidators(t *testing.T) {
	if err := ValidateHTTPURL("http://localhost:8080/hook"); err != nil {
		t.Fatalf("unexpected error for http url: %v", err)
	}
	if err := ValidateHTTPURL("https://example.com/return?a=1"); err != nil {
		t.Fatalf("unexpected error for https url: %v", err)
	}
	for _, bad := range []string{"", "javascript:alert(1)", "data:text/html,hi", "ftp://example.com", "/relative/path"} {
		if err := ValidateHTTPURL(bad); err == nil {
			t.Errorf("expected URL %q to be rejected", bad)
		}
	}

	for _, ok := range []string{"", "#0e7490", "#ABCDEF", "#123456"} {
		if err := ValidateHexColor(ok); err != nil {
			t.Errorf("expected color %q to be valid, got %v", ok, err)
		}
	}
	for _, bad := range []string{"red", "#fff", "0e7490", "#zzzzzz", "#000000;background:red"} {
		if err := ValidateHexColor(bad); err == nil {
			t.Errorf("expected color %q to be rejected", bad)
		}
	}
}

func TestNormalizeAllowedPaymentMethods(t *testing.T) {
	def, err := NormalizeAllowedPaymentMethods(nil)
	if err != nil || len(def) != 4 {
		t.Fatalf("expected 4 default methods, got %v err=%v", def, err)
	}
	dedup, err := NormalizeAllowedPaymentMethods([]PaymentMethod{"CARD", "atm", "card"})
	if err != nil || len(dedup) != 2 || dedup[0] != MethodCard || dedup[1] != MethodATM {
		t.Fatalf("unexpected dedup result: %v err=%v", dedup, err)
	}
	if _, err := NormalizeAllowedPaymentMethods([]PaymentMethod{"crypto"}); err == nil {
		t.Fatal("expected unsupported method to fail")
	}
}

func TestMergeFaultConfig(t *testing.T) {
	base := FaultConfig{WebhookDelayMs: 100, DuplicateDeliveryCount: 1}
	merged := MergeFaultConfig(base, FaultConfig{CorruptSignature: true, DuplicateDeliveryCount: 3})
	if merged.WebhookDelayMs != 100 || !merged.CorruptSignature || merged.DuplicateDeliveryCount != 3 {
		t.Fatalf("unexpected merged fault config: %+v", merged)
	}
}

func TestValidatePayoutTransition(t *testing.T) {
	valid := []struct {
		from PayoutStatus
		to   PayoutStatus
	}{
		{PayoutPending, PayoutProcessing},
		{PayoutPending, PayoutSucceeded},
		{PayoutPending, PayoutFailed},
		{PayoutProcessing, PayoutSucceeded},
		{PayoutProcessing, PayoutFailed},
	}
	for _, tc := range valid {
		if err := ValidatePayoutTransition(tc.from, tc.to); err != nil {
			t.Errorf("expected payout transition %s -> %s to be valid, got %v", tc.from, tc.to, err)
		}
	}

	invalid := []struct {
		from PayoutStatus
		to   PayoutStatus
	}{
		{PayoutPending, PayoutPending},
		{PayoutProcessing, PayoutPending},
		{PayoutProcessing, PayoutProcessing},
		{PayoutSucceeded, PayoutFailed},
		{PayoutSucceeded, PayoutProcessing},
		{PayoutFailed, PayoutSucceeded},
		{PayoutFailed, PayoutProcessing},
	}
	for _, tc := range invalid {
		if err := ValidatePayoutTransition(tc.from, tc.to); err == nil {
			t.Errorf("expected payout transition %s -> %s to be invalid", tc.from, tc.to)
		}
	}
}

func TestIsOpenForPayout(t *testing.T) {
	if !IsOpenForPayout(PayoutPending) || !IsOpenForPayout(PayoutProcessing) {
		t.Fatal("expected PENDING and PROCESSING to be open for payout")
	}
	if IsOpenForPayout(PayoutSucceeded) || IsOpenForPayout(PayoutFailed) {
		t.Fatal("expected SUCCEEDED and FAILED not to be open for payout")
	}
}
