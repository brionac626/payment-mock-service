package domain

import "fmt"

var allowedTransitions = map[SessionStatus]map[SessionStatus]bool{
	StatusPending: {
		StatusAwaitingAction: true,
		StatusAuthorized:     true,
		StatusSucceeded:      true,
		StatusFailed:         true,
		StatusExpired:        true,
	},
	StatusAwaitingAction: {
		StatusSucceeded: true,
		StatusExpired:   true,
		StatusFailed:    true,
	},
	StatusAuthorized: {
		StatusSucceeded: true,
		StatusVoided:    true,
		StatusExpired:   true,
	},
	StatusSucceeded: {
		StatusPartiallyRefunded: true,
		StatusRefunded:          true,
	},
	StatusPartiallyRefunded: {
		StatusPartiallyRefunded: true,
		StatusRefunded:          true,
	},
}

// ValidateTransition checks whether a payment session can move from `from` to `to`.
func ValidateTransition(from, to SessionStatus) error {
	next, ok := allowedTransitions[from]
	if !ok || !next[to] {
		return fmt.Errorf("invalid session status transition from %s to %s", from, to)
	}
	return nil
}

// CanRefund reports whether the session status allows initiating a refund.
func CanRefund(status SessionStatus) bool {
	return status == StatusSucceeded || status == StatusPartiallyRefunded
}

// IsOpenForPayment reports whether a session can still expire or accept a payment outcome.
func IsOpenForPayment(status SessionStatus) bool {
	return status == StatusPending || status == StatusAwaitingAction
}

var allowedPayoutTransitions = map[PayoutStatus]map[PayoutStatus]bool{
	PayoutPending: {
		PayoutProcessing: true,
		PayoutSucceeded:  true,
		PayoutFailed:     true,
	},
	PayoutProcessing: {
		PayoutSucceeded: true,
		PayoutFailed:    true,
	},
}

// ValidatePayoutTransition checks whether a payout can move from `from` to `to`.
func ValidatePayoutTransition(from, to PayoutStatus) error {
	next, ok := allowedPayoutTransitions[from]
	if !ok || !next[to] {
		return fmt.Errorf("invalid payout status transition from %s to %s", from, to)
	}
	return nil
}

// IsOpenForPayout reports whether a payout can still transition to a new status.
func IsOpenForPayout(status PayoutStatus) bool {
	return status == PayoutPending || status == PayoutProcessing
}

// MergeFaultConfig merges merchant defaults, session overrides, and request overrides.
func MergeFaultConfig(base, override FaultConfig) FaultConfig {
	out := base
	if override.WebhookDelayMs > 0 {
		out.WebhookDelayMs = override.WebhookDelayMs
	}
	if override.CorruptSignature {
		out.CorruptSignature = true
	}
	if override.DuplicateDeliveryCount > 0 {
		out.DuplicateDeliveryCount = override.DuplicateDeliveryCount
	}
	if override.AutoOutcome != "" {
		out.AutoOutcome = override.AutoOutcome
	}
	if override.AutoOutcomeDelayMs > 0 {
		out.AutoOutcomeDelayMs = override.AutoOutcomeDelayMs
	}
	if out.DuplicateDeliveryCount < 1 {
		out.DuplicateDeliveryCount = 1
	}
	return out
}
