package memory

import (
	"testing"

	"github.com/brionac626/payment-mock-service/internal/store"
	"github.com/brionac626/payment-mock-service/internal/store/storetest"
)

func TestMemoryStoreConformance(t *testing.T) {
	storetest.RunConformanceSuite(t, func(t *testing.T) store.Store {
		return New()
	})
}
