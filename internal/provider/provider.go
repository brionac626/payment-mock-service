package provider

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/brionac626/payment-mock-service/internal/domain"
)

// CreateSessionCommand carries normalized parameters passed from a provider intake route to the core service.
type CreateSessionCommand struct {
	IdempotencyKey        string
	OrderID               string
	OrderNumber           string
	Amount                domain.Money
	WebhookURL            string
	ReturnURL             string
	ExpiresInSeconds      int
	CaptureMethod         domain.CaptureMethod
	AllowedPaymentMethods []domain.PaymentMethod
	ProviderProfile       string
	Customer              domain.CustomerInfo
	Metadata              map[string]string
	FaultConfig           *domain.FaultConfig
}

// ServiceFacade exposes the minimal core operations needed by custom provider HTTP adapters.
type ServiceFacade interface {
	AuthenticateMerchant(ctx context.Context, apiKey string) (domain.Merchant, error)
	CreateSessionFromProvider(ctx context.Context, merchant domain.Merchant, cmd CreateSessionCommand) (domain.PaymentSession, string, error)
}

// Profile defines an extensible payment gateway wire protocol adapter.
type Profile interface {
	Name() string
	BuildWebhookBody(merchant domain.Merchant, event domain.CanonicalEvent) (body []byte, contentType string, err error)
	SignDelivery(merchant domain.Merchant, eventID string, rawBody []byte, now time.Time, corruptSig bool) map[string]string
	RegisterRoutes(group *echo.Group, facade ServiceFacade)
}

// Registry maintains registered provider profiles.
type Registry struct {
	mu       sync.RWMutex
	profiles map[string]Profile
}

// NewRegistry returns an empty provider profile registry.
func NewRegistry() *Registry {
	return &Registry{profiles: make(map[string]Profile)}
}

// Register adds a provider profile by name, panicking on duplicate names during startup wiring.
func (r *Registry) Register(p Profile) {
	r.mu.Lock()
	defer r.mu.Unlock()
	name := p.Name()
	if _, exists := r.profiles[name]; exists {
		panic(fmt.Sprintf("duplicate provider profile %q", name))
	}
	r.profiles[name] = p
}

// Get returns a registered profile by name.
func (r *Registry) Get(name string) (Profile, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.profiles[name]
	return p, ok
}

// Names returns all registered profile names sorted ascending.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.profiles))
	for name := range r.profiles {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
