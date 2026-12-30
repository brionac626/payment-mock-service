# Extending Payment Provider Profiles

`payment-mock-service` decouples its core state machine, storage layer, and durable webhook outbox from gateway wire protocols through [`provider.Profile`](internal/provider/provider.go).

Built-in profiles:
- `standard`: 100% compatible with the `commerce-backend` v1 contract (`X-Payment-Event-Id` + `X-Payment-Signature: t=<unix>,v1=<hex>`).
- `stripe-compat`: Demonstration adapter exposing `POST /providers/stripe-compat/v1/checkout/sessions` and emitting `Stripe-Signature` webhooks with Stripe-style event envelopes (`checkout.session.completed`, `charge.refunded`, etc.).

## Adding a New Gateway (e.g., ECPay, NewebPay, LINE Pay)

1. Create a new package under `internal/provider/<name>/profile.go`.
2. Implement the four methods of `provider.Profile`:
   - `Name() string` — unique slug (used as the route prefix `/providers/<name>` and `providerProfile` value on merchants/sessions).
   - `BuildWebhookBody(merchant domain.Merchant, event domain.CanonicalEvent) ([]byte, string, error)` — serializes canonical domain events into the gateway's JSON or `application/x-www-form-urlencoded` body.
   - `SignDelivery(merchant domain.Merchant, eventID string, rawBody []byte, now time.Time, corruptSig bool) map[string]string` — computes gateway-specific auth headers dynamically at send time (e.g., `CheckMacValue` for ECPay or `X-LINE-Authorization` for LINE Pay). Respect `corruptSig == true` so fault injection works seamlessly.
   - `RegisterRoutes(group *echo.Group, facade provider.ServiceFacade)` — optional custom checkout creation endpoints that translate gateway-shaped payloads into `facade.CreateSessionFromProvider(...)`.
3. Register the profile in `cmd/server/main.go`:
   ```go
   reg.Register(ecpay.New())
   ```
4. Configure a merchant in `merchants.yaml` (or via `/console`) with `providerProfile: "ecpay"`.
