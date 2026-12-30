package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStorageDriverAutoDetection(t *testing.T) {
	t.Run("defaults to memory", func(t *testing.T) {
		t.Setenv("STORAGE_DRIVER", "")
		t.Setenv("DATABASE_URL", "")
		t.Setenv("SQLITE_PATH", "")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load failed: %v", err)
		}
		if cfg.StorageDriver != DriverMemory {
			t.Fatalf("expected memory driver, got %q", cfg.StorageDriver)
		}
		if !cfg.ConsoleAllowUnauthenticated {
			t.Fatal("expected unauthenticated console allowed by default when CONSOLE_ADMIN_KEY is empty")
		}
		if len(cfg.Merchants) != 1 || cfg.Merchants[0].ID != "default" {
			t.Fatalf("expected synthesized default merchant, got %+v", cfg.Merchants)
		}
	})

	t.Run("postgres url auto-detects postgres", func(t *testing.T) {
		t.Setenv("STORAGE_DRIVER", "")
		t.Setenv("DATABASE_URL", "postgres://commerce:secret@localhost:5432/payment_mock?sslmode=disable")
		t.Setenv("SQLITE_PATH", "")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load failed: %v", err)
		}
		if cfg.StorageDriver != DriverPostgres {
			t.Fatalf("expected postgres driver, got %q", cfg.StorageDriver)
		}
	})

	t.Run("sqlite path auto-detects sqlite", func(t *testing.T) {
		t.Setenv("STORAGE_DRIVER", "")
		t.Setenv("DATABASE_URL", "")
		t.Setenv("SQLITE_PATH", "/tmp/mock.db")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load failed: %v", err)
		}
		if cfg.StorageDriver != DriverSQLite {
			t.Fatalf("expected sqlite driver, got %q", cfg.StorageDriver)
		}
	})

	t.Run("explicit postgres without url fails", func(t *testing.T) {
		t.Setenv("STORAGE_DRIVER", "postgres")
		t.Setenv("DATABASE_URL", "")
		if _, err := Load(); err == nil {
			t.Fatal("expected error when STORAGE_DRIVER=postgres without DATABASE_URL")
		}
	})

	t.Run("unsupported driver fails", func(t *testing.T) {
		t.Setenv("STORAGE_DRIVER", "oracle")
		if _, err := Load(); err == nil {
			t.Fatal("expected error for unsupported driver")
		}
	})
}

func TestLoadMerchantsYAMLAndConsoleAuth(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "merchants.yaml")
	content := []byte(`
merchants:
  - id: demo-a
    displayName: "Demo A"
    apiKey: "key-a"
    webhookSecret: "sec-a"
    defaultWebhookUrl: "https://demo-a.example/hook"
    defaultCurrency: "jpy"
    providerProfile: "stripe-compat"
    branding:
      accentColor: "#4f46e5"
    faultConfig:
      webhookDelayMs: 50
`)
	if err := os.WriteFile(yamlPath, content, 0o600); err != nil {
		t.Fatalf("write yaml: %v", err)
	}

	t.Setenv("STORAGE_DRIVER", "memory")
	t.Setenv("MERCHANTS_CONFIG", yamlPath)
	t.Setenv("CONSOLE_ADMIN_KEY", "super-secret")
	t.Setenv("WEBHOOK_RETRY_DELAYS", "100ms, 500ms")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.ConsoleAllowUnauthenticated {
		t.Fatal("expected console auth enforced when CONSOLE_ADMIN_KEY is set")
	}
	if len(cfg.WebhookRetryDelays) != 2 || cfg.WebhookRetryDelays[0] != 100*time.Millisecond {
		t.Fatalf("unexpected retry delays: %v", cfg.WebhookRetryDelays)
	}
	if len(cfg.Merchants) != 2 {
		t.Fatalf("expected default + demo-a (2 merchants), got %d", len(cfg.Merchants))
	}
	if cfg.Merchants[1].ID != "demo-a" || cfg.Merchants[1].DefaultCurrency != "JPY" || cfg.Merchants[1].ProviderProfile != "stripe-compat" {
		t.Fatalf("unexpected demo-a merchant: %+v", cfg.Merchants[1])
	}
	if cfg.Merchants[1].DefaultFault.DuplicateDeliveryCount != 1 {
		t.Fatalf("expected default duplicate count 1, got %d", cfg.Merchants[1].DefaultFault.DuplicateDeliveryCount)
	}
}

func TestInvalidMerchantYAML(t *testing.T) {
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "bad.yaml")
	content := []byte(`
merchants:
  - id: bad
    apiKey: "k"
    webhookSecret: "s"
    branding:
      accentColor: "not-a-hex"
`)
	if err := os.WriteFile(yamlPath, content, 0o600); err != nil {
		t.Fatalf("write yaml: %v", err)
	}
	t.Setenv("STORAGE_DRIVER", "memory")
	t.Setenv("MERCHANTS_CONFIG", yamlPath)
	if _, err := Load(); err == nil {
		t.Fatal("expected error for invalid accentColor")
	}
}
