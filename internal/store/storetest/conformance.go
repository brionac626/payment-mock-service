package storetest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/brionac626/payment-mock-service/internal/domain"
	"github.com/brionac626/payment-mock-service/internal/store"
)

// RunConformanceSuite verifies identical behavior across memory, sqlite, and postgres store backends.
func RunConformanceSuite(t *testing.T, newStore func(t *testing.T) store.Store) {
	t.Helper()
	ctx := context.Background()

	t.Run("merchant_upsert_and_apikey_lookup", func(t *testing.T) {
		s := newStore(t)
		m := domain.Merchant{
			ID:              "m1",
			DisplayName:     "Demo One",
			APIKey:          "api-key-one",
			WebhookSecret:   "whsec-one",
			DefaultCurrency: "TWD",
			ProviderProfile: "standard",
			Branding:        domain.MerchantBranding{DisplayName: "Demo One", AccentColor: "#0e7490"},
			DefaultFault:    domain.FaultConfig{DuplicateDeliveryCount: 1},
			IsActive:        true,
		}
		if err := s.UpsertMerchant(ctx, m); err != nil {
			t.Fatalf("upsert merchant: %v", err)
		}
		got, err := s.GetMerchantByAPIKey(ctx, "api-key-one")
		if err != nil || got.ID != "m1" {
			t.Fatalf("lookup by api key failed: got=%+v err=%v", got, err)
		}
		if _, err := s.GetMerchantByAPIKey(ctx, "wrong-key"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expected ErrNotFound for wrong key, got %v", err)
		}
		// Inactive merchant must not match API key lookup.
		m.IsActive = false
		if err := s.UpsertMerchant(ctx, m); err != nil {
			t.Fatalf("deactivate merchant: %v", err)
		}
		if _, err := s.GetMerchantByAPIKey(ctx, "api-key-one"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expected ErrNotFound for inactive merchant, got %v", err)
		}
	})

	t.Run("session_idempotency_and_rollback", func(t *testing.T) {
		s := newStore(t)
		seedMerchant(t, s, "m1", "k1")
		seedMerchant(t, s, "m2", "k2")

		sess := sampleSession("ps_1", "m1", "ord_1", "idem-1", 1000, time.Now().UTC().Add(10*time.Minute))
		errRollback := errors.New("boom")
		err := s.WithTx(ctx, func(tx store.Tx) error {
			if _, err := tx.CreateSession(ctx, sess); err != nil {
				return err
			}
			return errRollback
		})
		if !errors.Is(err, errRollback) {
			t.Fatalf("expected rollback error, got %v", err)
		}
		if _, err := s.GetSession(ctx, "ps_1"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expected rolled back session to not exist, got %v", err)
		}

		// Commit for m1.
		if err := s.WithTx(ctx, func(tx store.Tx) error {
			_, err := tx.CreateSession(ctx, sess)
			return err
		}); err != nil {
			t.Fatalf("create session: %v", err)
		}

		// Same idempotency key for same merchant conflicts.
		dup := sampleSession("ps_2", "m1", "ord_2", "idem-1", 1000, time.Now().UTC().Add(10*time.Minute))
		if err := s.WithTx(ctx, func(tx store.Tx) error {
			_, err := tx.CreateSession(ctx, dup)
			return err
		}); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("expected ErrConflict for duplicate idempotency key, got %v", err)
		}

		// Same idempotency key for a different merchant succeeds (cross-merchant isolation).
		other := sampleSession("ps_3", "m2", "ord_3", "idem-1", 1000, time.Now().UTC().Add(10*time.Minute))
		if err := s.WithTx(ctx, func(tx store.Tx) error {
			_, err := tx.CreateSession(ctx, other)
			return err
		}); err != nil {
			t.Fatalf("expected cross-merchant idempotency key allowed, got %v", err)
		}

		page, err := s.ListSessions(ctx, store.SessionFilter{MerchantID: "m1"})
		if err != nil || page.TotalItems != 1 || page.Items[0].SessionID != "ps_1" {
			t.Fatalf("unexpected m1 sessions: %+v err=%v", page, err)
		}
	})

	t.Run("concurrent_simulate_and_refund_guard", func(t *testing.T) {
		s := newStore(t)
		seedMerchant(t, s, "m1", "k1")
		sess := sampleSession("ps_race", "m1", "ord_race", "", 1000, time.Now().UTC().Add(10*time.Minute))
		if err := s.WithTx(ctx, func(tx store.Tx) error {
			_, err := tx.CreateSession(ctx, sess)
			return err
		}); err != nil {
			t.Fatalf("seed session: %v", err)
		}

		// 10 goroutines race to transition PENDING -> SUCCEEDED; exactly 1 wins.
		var wg sync.WaitGroup
		wins := make(chan bool, 10)
		for range 10 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				err := s.WithTx(ctx, func(tx store.Tx) error {
					cur, err := tx.GetSessionForUpdate(ctx, "ps_race")
					if err != nil {
						return err
					}
					if cur.Status != domain.StatusPending {
						return store.ErrConflict
					}
					cur.Status = domain.StatusSucceeded
					cur.CapturedAmountMinor = cur.AmountMinor
					_, err = tx.UpdateSession(ctx, cur)
					return err
				})
				wins <- err == nil
			}()
		}
		wg.Wait()
		close(wins)
		winCount := 0
		for w := range wins {
			if w {
				winCount++
			}
		}
		if winCount != 1 {
			t.Fatalf("expected exactly 1 winner in concurrent transition, got %d", winCount)
		}

		// 5 goroutines each attempt a 600 minor refund against 1000 captured; exactly 1 succeeds.
		rWins := make(chan bool, 5)
		for range 5 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				err := s.WithTx(ctx, func(tx store.Tx) error {
					cur, err := tx.GetSessionForUpdate(ctx, "ps_race")
					if err != nil {
						return err
					}
					if cur.RefundedAmountMinor+600 > cur.CapturedAmountMinor {
						return store.ErrConflict
					}
					cur.RefundedAmountMinor += 600
					cur.Status = domain.StatusPartiallyRefunded
					if _, err := tx.UpdateSession(ctx, cur); err != nil {
						return err
					}
					_, err = tx.CreateRefund(ctx, domain.RefundRecord{
						RefundID:    domain.NewPrefixedID("rf_"),
						SessionID:   cur.SessionID,
						MerchantID:  cur.MerchantID,
						Status:      domain.RefundSucceeded,
						AmountMinor: 600,
						Currency:    cur.Currency,
						Reason:      "partial",
					})
					return err
				})
				rWins <- err == nil
			}()
		}
		wg.Wait()
		close(rWins)
		rCount := 0
		for w := range rWins {
			if w {
				rCount++
			}
		}
		if rCount != 1 {
			t.Fatalf("expected exactly 1 partial refund to succeed, got %d", rCount)
		}
	})

	t.Run("webhook_outbox_claim_attempt_and_expiry", func(t *testing.T) {
		s := newStore(t)
		seedMerchant(t, s, "m1", "k1")
		now := time.Now().UTC()
		expired := sampleSession("ps_exp", "m1", "ord_exp", "", 500, now.Add(-1*time.Minute))
		future := sampleSession("ps_fut", "m1", "ord_fut", "", 500, now.Add(10*time.Minute))

		if err := s.WithTx(ctx, func(tx store.Tx) error {
			if _, err := tx.CreateSession(ctx, expired); err != nil {
				return err
			}
			if _, err := tx.CreateSession(ctx, future); err != nil {
				return err
			}
			_, err := tx.EnqueueWebhookDelivery(ctx, domain.WebhookDelivery{
				ID:              "dlv_due",
				SessionID:       "ps_exp",
				MerchantID:      "m1",
				ProviderProfile: "standard",
				EventID:         "evt_1",
				EventType:       "payment.expired",
				TargetURL:       "http://127.0.0.1:1/hook",
				ContentType:     "application/json",
				Payload:         []byte(`{"eventId":"evt_1"}`),
				Status:          domain.DeliveryPending,
				MaxAttempts:     3,
				NextAttemptAt:   now.Add(-5 * time.Second),
			})
			return err
		}); err != nil {
			t.Fatalf("seed outbox/expiry: %v", err)
		}

		// Check expiry query
		var expList []domain.PaymentSession
		if err := s.WithTx(ctx, func(tx store.Tx) error {
			var err error
			expList, err = tx.ListExpiredSessionsForUpdate(ctx, now, 10)
			return err
		}); err != nil {
			t.Fatalf("list expired: %v", err)
		}
		if len(expList) != 1 || expList[0].SessionID != "ps_exp" {
			t.Fatalf("expected only ps_exp expired, got %+v", expList)
		}

		// Claim due delivery
		var claimed []domain.WebhookDelivery
		if err := s.WithTx(ctx, func(tx store.Tx) error {
			var err error
			claimed, err = tx.ClaimDueDeliveries(ctx, now, 10)
			return err
		}); err != nil {
			t.Fatalf("claim due: %v", err)
		}
		if len(claimed) != 1 || claimed[0].ID != "dlv_due" {
			t.Fatalf("expected dlv_due claimed, got %+v", claimed)
		}

		// Immediate second claim must return empty due to lease.
		var claimedAgain []domain.WebhookDelivery
		if err := s.WithTx(ctx, func(tx store.Tx) error {
			var err error
			claimedAgain, err = tx.ClaimDueDeliveries(ctx, now, 10)
			return err
		}); err != nil {
			t.Fatalf("claim again: %v", err)
		}
		if len(claimedAgain) != 0 {
			t.Fatalf("expected 0 deliveries while leased, got %d", len(claimedAgain))
		}

		status := int32(200)
		snippet := "ok"
		if err := s.WithTx(ctx, func(tx store.Tx) error {
			if err := tx.InsertWebhookAttempt(ctx, domain.WebhookAttempt{
				ID:                  "att_1",
				DeliveryID:          "dlv_due",
				SessionID:           "ps_exp",
				EventID:             "evt_1",
				EventType:           "payment.expired",
				AttemptNumber:       1,
				RequestHeaders:      map[string]string{"X-Payment-Event-Id": "evt_1"},
				HTTPStatus:          &status,
				ResponseBodySnippet: &snippet,
				LatencyMs:           12,
			}); err != nil {
				return err
			}
			d := claimed[0]
			d.Attempts = 1
			d.Status = domain.DeliveryDelivered
			d.LastHTTPStatus = &status
			return tx.UpdateDeliveryResult(ctx, d)
		}); err != nil {
			t.Fatalf("record attempt: %v", err)
		}

		attempts, err := s.ListWebhookAttemptsBySession(ctx, "ps_exp")
		if err != nil || len(attempts) != 1 || attempts[0].RequestHeaders["X-Payment-Event-Id"] != "evt_1" {
			t.Fatalf("unexpected attempts: %+v err=%v", attempts, err)
		}

		stats, err := s.GetOverviewStats(ctx)
		if err != nil || stats.TotalMerchants != 1 || stats.TotalSessions != 2 || stats.DeliveredDeliveries != 1 {
			t.Fatalf("unexpected overview stats: %+v err=%v", stats, err)
		}
	})

	t.Run("payout_crud_idempotency_and_outbox", func(t *testing.T) {
		s := newStore(t)
		seedMerchant(t, s, "m1", "k1")
		seedMerchant(t, s, "m2", "k2")

		now := time.Now().UTC()
		p1 := samplePayout("po_1", "m1", "wd_1", "po-idem-1", 5000)
		p1.CreatedAt = now

		if err := s.WithTx(ctx, func(tx store.Tx) error {
			_, err := tx.CreatePayout(ctx, p1)
			return err
		}); err != nil {
			t.Fatalf("create payout: %v", err)
		}

		// Same idempotency key for same merchant conflicts.
		pDup := samplePayout("po_2", "m1", "wd_2", "po-idem-1", 5000)
		if err := s.WithTx(ctx, func(tx store.Tx) error {
			_, err := tx.CreatePayout(ctx, pDup)
			return err
		}); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("expected ErrConflict for duplicate payout idempotency key, got %v", err)
		}

		// Lookup by idempotency key works.
		if err := s.WithTx(ctx, func(tx store.Tx) error {
			got, err := tx.GetPayoutByIdempotencyKey(ctx, "m1", "po-idem-1")
			if err != nil || got.PayoutID != "po_1" {
				t.Fatalf("GetPayoutByIdempotencyKey failed: got=%+v err=%v", got, err)
			}
			return nil
		}); err != nil {
			t.Fatalf("idempotency lookup tx failed: %v", err)
		}

		// Cross-merchant idempotency key succeeds.
		pOther := samplePayout("po_3", "m2", "wd_3", "po-idem-1", 2500)
		if err := s.WithTx(ctx, func(tx store.Tx) error {
			_, err := tx.CreatePayout(ctx, pOther)
			return err
		}); err != nil {
			t.Fatalf("expected cross-merchant payout idempotency key allowed, got %v", err)
		}

		// Update payout status and enqueue payout webhook delivery (empty SessionID, non-empty PayoutID).
		if err := s.WithTx(ctx, func(tx store.Tx) error {
			cur, err := tx.GetPayoutForUpdate(ctx, "po_1")
			if err != nil {
				return err
			}
			cur.Status = domain.PayoutSucceeded
			evtID := "evt_po_1"
			evtType := "payout.succeeded"
			cur.LastEventID = &evtID
			cur.LastEventType = &evtType
			cur.LastEventPayload = []byte(`{"eventId":"evt_po_1"}`)
			if _, err := tx.UpdatePayout(ctx, cur); err != nil {
				return err
			}
			_, err = tx.EnqueueWebhookDelivery(ctx, domain.WebhookDelivery{
				ID:              "dlv_po_1",
				PayoutID:        "po_1",
				MerchantID:      "m1",
				ProviderProfile: "standard",
				EventID:         evtID,
				EventType:       evtType,
				TargetURL:       "http://127.0.0.1:1/hook",
				ContentType:     "application/json",
				Payload:         cur.LastEventPayload,
				Status:          domain.DeliveryPending,
				MaxAttempts:     3,
				NextAttemptAt:   now.Add(-time.Second),
			})
			return err
		}); err != nil {
			t.Fatalf("update payout and enqueue delivery: %v", err)
		}

		page, err := s.ListPayouts(ctx, store.PayoutFilter{MerchantID: "m1", Status: string(domain.PayoutSucceeded)})
		if err != nil || page.TotalItems != 1 || page.Items[0].PayoutID != "po_1" {
			t.Fatalf("unexpected payout list: %+v err=%v", page, err)
		}

		dlvs, err := s.ListWebhookDeliveries(ctx, store.DeliveryFilter{PayoutID: "po_1"})
		if err != nil || dlvs.TotalItems != 1 || dlvs.Items[0].PayoutID != "po_1" || dlvs.Items[0].SessionID != "" {
			t.Fatalf("unexpected payout deliveries: %+v err=%v", dlvs, err)
		}

		var claimed []domain.WebhookDelivery
		if err := s.WithTx(ctx, func(tx store.Tx) error {
			var err error
			claimed, err = tx.ClaimDueDeliveries(ctx, now, 10)
			return err
		}); err != nil || len(claimed) != 1 || claimed[0].PayoutID != "po_1" {
			t.Fatalf("unexpected claimed payout deliveries: %+v err=%v", claimed, err)
		}

		sc := int32(200)
		if err := s.WithTx(ctx, func(tx store.Tx) error {
			if err := tx.InsertWebhookAttempt(ctx, domain.WebhookAttempt{
				ID:             "att_po_1",
				DeliveryID:     "dlv_po_1",
				PayoutID:       "po_1",
				EventID:        "evt_po_1",
				EventType:      "payout.succeeded",
				AttemptNumber:  1,
				RequestHeaders: map[string]string{"X-Payment-Event-Id": "evt_po_1"},
				HTTPStatus:     &sc,
				LatencyMs:      8,
			}); err != nil {
				return err
			}
			d := claimed[0]
			d.Attempts = 1
			d.Status = domain.DeliveryDelivered
			d.LastHTTPStatus = &sc
			return tx.UpdateDeliveryResult(ctx, d)
		}); err != nil {
			t.Fatalf("insert payout attempt: %v", err)
		}

		atts, err := s.ListWebhookAttemptsByPayout(ctx, "po_1")
		if err != nil || len(atts) != 1 || atts[0].PayoutID != "po_1" || atts[0].SessionID != "" {
			t.Fatalf("unexpected payout attempts: %+v err=%v", atts, err)
		}

		stats, err := s.GetOverviewStats(ctx)
		if err != nil || stats.TotalPayouts != 2 || stats.PayoutsByStatus["SUCCEEDED"] != 1 || stats.PayoutsByStatus["PENDING"] != 1 {
			t.Fatalf("unexpected overview stats with payouts: %+v err=%v", stats, err)
		}
	})
}

func seedMerchant(t *testing.T, s store.Store, id, apiKey string) {
	t.Helper()
	err := s.UpsertMerchant(context.Background(), domain.Merchant{
		ID:              id,
		DisplayName:     id,
		APIKey:          apiKey,
		WebhookSecret:   "sec-" + id,
		DefaultCurrency: "TWD",
		ProviderProfile: "standard",
		IsActive:        true,
	})
	if err != nil {
		t.Fatalf("seed merchant %s: %v", id, err)
	}
}

func sampleSession(id, merchantID, orderID, idemKey string, amount int64, expiresAt time.Time) domain.PaymentSession {
	return domain.PaymentSession{
		SessionID:             id,
		MerchantID:            merchantID,
		ProviderProfile:       "standard",
		IdempotencyKey:        idemKey,
		OrderID:               orderID,
		OrderNumber:           "ORD-" + orderID,
		Status:                domain.StatusPending,
		AmountMinor:           amount,
		Currency:              "TWD",
		CaptureMethod:         domain.CaptureAutomatic,
		AllowedPaymentMethods: []domain.PaymentMethod{domain.MethodCard},
		WebhookURL:            "http://127.0.0.1:1/hook",
		ReturnURL:             "http://127.0.0.1:1/return",
		Metadata:              map[string]string{"env": "test"},
		FaultConfig:           domain.FaultConfig{DuplicateDeliveryCount: 1},
		ExpiresAt:             expiresAt,
	}
}

func samplePayout(id, merchantID, refID, idemKey string, amount int64) domain.Payout {
	return domain.Payout{
		PayoutID:        id,
		MerchantID:      merchantID,
		ProviderProfile: "standard",
		IdempotencyKey:  idemKey,
		ReferenceID:     refID,
		OrderNumber:     "WD-" + refID,
		Status:          domain.PayoutPending,
		AmountMinor:     amount,
		Currency:        "USD",
		Destination:     domain.PayoutDestination{Type: "bank_account", Label: "Demo Bank ****1234"},
		WebhookURL:      "http://127.0.0.1:1/hook",
		Metadata:        map[string]string{"direction": "withdraw"},
		FaultConfig:     domain.FaultConfig{DuplicateDeliveryCount: 1},
	}
}
