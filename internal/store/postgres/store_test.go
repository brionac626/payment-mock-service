package postgres

import (
	"context"
	"os"
	"testing"

	"github.com/brionac626/payment-mock-service/internal/store"
	"github.com/brionac626/payment-mock-service/internal/store/storetest"
)

func TestPostgresStoreConformance(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping postgres conformance suite")
	}
	storetest.RunConformanceSuite(t, func(t *testing.T) store.Store {
		ctx := context.Background()
		s, err := Open(ctx, dsn)
		if err != nil {
			t.Fatalf("open postgres store: %v", err)
		}
		if _, err := s.pool.Exec(ctx, `TRUNCATE TABLE webhook_attempts, webhook_deliveries, refund_records, payment_sessions, merchants CASCADE`); err != nil {
			_ = s.Close()
			t.Fatalf("truncate tables: %v", err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}
