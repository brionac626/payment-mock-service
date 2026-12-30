package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/brionac626/payment-mock-service/internal/domain"
)

const (
	DriverMemory   = "memory"
	DriverSQLite   = "sqlite"
	DriverPostgres = "postgres"
)

// Config configures the standalone payment-mock-service.
type Config struct {
	Port                        string
	PublicBaseURL               string
	StorageDriver               string
	SQLitePath                  string
	DatabaseURL                 string
	MerchantAPIKey              string
	WebhookSecret               string
	MerchantsConfigPath         string
	Merchants                   []domain.Merchant
	WebhookRetryDelays          []time.Duration
	WebhookPollInterval         time.Duration
	ExpirySweepInterval         time.Duration
	CORSAllowedOrigins          []string
	ConsoleAdminKey             string
	ConsoleAllowUnauthenticated bool
	ProblemTypeBaseURL          string
	ServiceVersion              string
}

type merchantsFile struct {
	Merchants []merchantYAML `yaml:"merchants"`
}

type merchantYAML struct {
	ID                string                  `yaml:"id"`
	DisplayName       string                  `yaml:"displayName"`
	APIKey            string                  `yaml:"apiKey"`
	WebhookSecret     string                  `yaml:"webhookSecret"`
	DefaultWebhookURL string                  `yaml:"defaultWebhookUrl"`
	DefaultReturnURL  string                  `yaml:"defaultReturnUrl"`
	DefaultCurrency   string                  `yaml:"defaultCurrency"`
	ProviderProfile   string                  `yaml:"providerProfile"`
	IsActive          *bool                   `yaml:"isActive"`
	Branding          domain.MerchantBranding `yaml:"branding"`
	FaultConfig       domain.FaultConfig      `yaml:"faultConfig"`
}

// Load reads Config from environment variables and optional MERCHANTS_CONFIG YAML.
func Load() (Config, error) {
	databaseURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	sqlitePath := strings.TrimSpace(os.Getenv("SQLITE_PATH"))
	driver := strings.ToLower(strings.TrimSpace(os.Getenv("STORAGE_DRIVER")))

	if driver == "" {
		switch {
		case strings.HasPrefix(databaseURL, "postgres://") || strings.HasPrefix(databaseURL, "postgresql://"):
			driver = DriverPostgres
		case sqlitePath != "":
			driver = DriverSQLite
		default:
			driver = DriverMemory
		}
	}

	switch driver {
	case DriverMemory:
	case DriverSQLite:
		if sqlitePath == "" {
			sqlitePath = "./data/payment-mock.db"
		}
	case DriverPostgres:
		if databaseURL == "" {
			return Config{}, fmt.Errorf("DATABASE_URL is required when STORAGE_DRIVER=postgres")
		}
	default:
		return Config{}, fmt.Errorf("unsupported STORAGE_DRIVER %q (must be memory, sqlite, or postgres)", driver)
	}

	retryDelays, err := envDurationCSV("WEBHOOK_RETRY_DELAYS", []time.Duration{
		1 * time.Second,
		5 * time.Second,
		30 * time.Second,
		2 * time.Minute,
	})
	if err != nil {
		return Config{}, err
	}

	consoleAdminKey := strings.TrimSpace(os.Getenv("CONSOLE_ADMIN_KEY"))
	allowUnauth := consoleAdminKey == ""
	if v := strings.TrimSpace(os.Getenv("CONSOLE_ALLOW_UNAUTHENTICATED")); v != "" {
		parsed, parseErr := strconv.ParseBool(v)
		if parseErr != nil {
			return Config{}, fmt.Errorf("invalid CONSOLE_ALLOW_UNAUTHENTICATED %q", v)
		}
		allowUnauth = parsed
	}

	cfg := Config{
		Port:                        envString("PORT", "8081"),
		PublicBaseURL:               strings.TrimRight(envString("PUBLIC_BASE_URL", "http://localhost:8081"), "/"),
		StorageDriver:               driver,
		SQLitePath:                  sqlitePath,
		DatabaseURL:                 databaseURL,
		MerchantAPIKey:              envString("MERCHANT_API_KEY", "dev-merchant-api-key"),
		WebhookSecret:               envString("WEBHOOK_SECRET", "dev-webhook-hmac-secret"),
		MerchantsConfigPath:         strings.TrimSpace(os.Getenv("MERCHANTS_CONFIG")),
		WebhookRetryDelays:          retryDelays,
		WebhookPollInterval:         envDuration("WEBHOOK_POLL_INTERVAL", 1*time.Second),
		ExpirySweepInterval:         envDuration("EXPIRY_SWEEP_INTERVAL", 15*time.Second),
		CORSAllowedOrigins:          envCSV("CORS_ALLOWED_ORIGINS", []string{"http://localhost:3000", "http://localhost:5173"}),
		ConsoleAdminKey:             consoleAdminKey,
		ConsoleAllowUnauthenticated: allowUnauth,
		ProblemTypeBaseURL:          strings.TrimRight(envString("PROBLEM_TYPE_BASE_URL", "https://payment-mock.local/problems"), "/"),
		ServiceVersion:              envString("SERVICE_VERSION", "0.1.0"),
	}

	merchants, err := loadMerchants(cfg.MerchantsConfigPath, cfg.MerchantAPIKey, cfg.WebhookSecret)
	if err != nil {
		return Config{}, err
	}
	cfg.Merchants = merchants
	return cfg, nil
}

func loadMerchants(path, defaultAPIKey, defaultWebhookSecret string) ([]domain.Merchant, error) {
	now := time.Now().UTC()
	var merchants []domain.Merchant
	hasDefault := false
	seenIDs := make(map[string]bool)

	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read MERCHANTS_CONFIG %s: %w", path, err)
		}
		var parsed merchantsFile
		if err := yaml.Unmarshal(raw, &parsed); err != nil {
			return nil, fmt.Errorf("parse MERCHANTS_CONFIG %s: %w", path, err)
		}
		for _, item := range parsed.Merchants {
			id := strings.TrimSpace(item.ID)
			if id == "" {
				return nil, fmt.Errorf("merchant id is required in %s", path)
			}
			if seenIDs[id] {
				return nil, fmt.Errorf("duplicate merchant id %q in %s", id, path)
			}
			seenIDs[id] = true

			if strings.TrimSpace(item.APIKey) == "" || strings.TrimSpace(item.WebhookSecret) == "" {
				return nil, fmt.Errorf("merchant %q requires apiKey and webhookSecret", id)
			}
			if item.DefaultWebhookURL != "" {
				if err := domain.ValidateHTTPURL(item.DefaultWebhookURL); err != nil {
					return nil, fmt.Errorf("merchant %q defaultWebhookUrl: %w", id, err)
				}
			}
			if item.DefaultReturnURL != "" {
				if err := domain.ValidateHTTPURL(item.DefaultReturnURL); err != nil {
					return nil, fmt.Errorf("merchant %q defaultReturnUrl: %w", id, err)
				}
			}
			if err := domain.ValidateHexColor(item.Branding.AccentColor); err != nil {
				return nil, fmt.Errorf("merchant %q branding.accentColor: %w", id, err)
			}
			if item.Branding.LogoURL != "" {
				if err := domain.ValidateHTTPURL(item.Branding.LogoURL); err != nil {
					return nil, fmt.Errorf("merchant %q branding.logoUrl: %w", id, err)
				}
			}

			displayName := strings.TrimSpace(item.DisplayName)
			if displayName == "" {
				displayName = id
			}
			currency := strings.ToUpper(strings.TrimSpace(item.DefaultCurrency))
			if currency == "" {
				currency = "TWD"
			}
			if len(currency) != 3 {
				return nil, fmt.Errorf("merchant %q defaultCurrency must be 3-letter ISO code", id)
			}
			profile := strings.TrimSpace(item.ProviderProfile)
			if profile == "" {
				profile = "standard"
			}
			active := true
			if item.IsActive != nil {
				active = *item.IsActive
			}
			branding := item.Branding
			if branding.DisplayName == "" {
				branding.DisplayName = displayName
			}
			if branding.AccentColor == "" {
				branding.AccentColor = "#0e7490"
			}
			fault := item.FaultConfig
			if fault.DuplicateDeliveryCount < 1 {
				fault.DuplicateDeliveryCount = 1
			}

			if id == "default" {
				hasDefault = true
			}
			merchants = append(merchants, domain.Merchant{
				ID:                id,
				DisplayName:       displayName,
				APIKey:            strings.TrimSpace(item.APIKey),
				WebhookSecret:     strings.TrimSpace(item.WebhookSecret),
				DefaultWebhookURL: strings.TrimSpace(item.DefaultWebhookURL),
				DefaultReturnURL:  strings.TrimSpace(item.DefaultReturnURL),
				DefaultCurrency:   currency,
				ProviderProfile:   profile,
				Branding:          branding,
				DefaultFault:      fault,
				IsActive:          active,
				CreatedAt:         now,
				UpdatedAt:         now,
			})
		}
	}

	if !hasDefault {
		merchants = append([]domain.Merchant{{
			ID:              "default",
			DisplayName:     "Default Merchant",
			APIKey:          defaultAPIKey,
			WebhookSecret:   defaultWebhookSecret,
			DefaultCurrency: "TWD",
			ProviderProfile: "standard",
			Branding: domain.MerchantBranding{
				DisplayName: "Mock Payment Simulator",
				AccentColor: "#0e7490",
				FooterNote:  "僅供開發與 Demo 測試使用",
			},
			DefaultFault: domain.FaultConfig{
				DuplicateDeliveryCount: 1,
			},
			IsActive:  true,
			CreatedAt: now,
			UpdatedAt: now,
		}}, merchants...)
	}

	return merchants, nil
}

func envString(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return fallback
	}
	return d
}

func envDurationCSV(key string, fallback []time.Duration) ([]time.Duration, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback, nil
	}
	parts := strings.Split(v, ",")
	out := make([]time.Duration, 0, len(parts))
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		d, err := time.ParseDuration(trimmed)
		if err != nil || d < 0 {
			return nil, fmt.Errorf("invalid duration %q in %s", trimmed, key)
		}
		out = append(out, d)
	}
	if len(out) == 0 {
		return fallback, nil
	}
	return out, nil
}

func envCSV(key string, fallback []string) []string {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return fallback
	}
	return out
}
