package sqlite

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/brionac626/payment-mock-service/internal/store"
	"github.com/brionac626/payment-mock-service/internal/store/storetest"
)

func TestSQLiteStoreConformance(t *testing.T) {
	storetest.RunConformanceSuite(t, func(t *testing.T) store.Store {
		dbPath := filepath.Join(t.TempDir(), "test.db")
		s, err := Open(context.Background(), dbPath)
		if err != nil {
			t.Fatalf("open sqlite store: %v", err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}
