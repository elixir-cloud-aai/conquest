package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoad_StorageGatewayKeysDefaults(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.StorageGatewayKeyID != "" || cfg.StorageGatewayPreviousSecret != "" || !cfg.StorageGatewayPreviousUntil.IsZero() {
		t.Errorf("key settings = %q, %q, %v", cfg.StorageGatewayKeyID, cfg.StorageGatewayPreviousSecret, cfg.StorageGatewayPreviousUntil)
	}
	// on during the transition; a later release turns it off by default
	if !cfg.StorageGatewayLegacyURLs {
		t.Error("StorageGatewayLegacyURLs = false by default")
	}
}

func TestLoad_StorageGatewayKeyRotation(t *testing.T) {
	t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
	t.Setenv("CONQUEST_STORAGE_GATEWAY_SECRET", strings.Repeat("s", 32))
	t.Setenv("CONQUEST_STORAGE_GATEWAY_KEY_ID", "k2")
	t.Setenv("CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET", strings.Repeat("p", 32))
	t.Setenv("CONQUEST_STORAGE_GATEWAY_PREVIOUS_KEY_ID", "k1")
	t.Setenv("CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET_UNTIL", "2026-12-15T12:00:00Z")
	t.Setenv("CONQUEST_STORAGE_GATEWAY_LEGACY_URLS", "false")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	until := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if cfg.StorageGatewayKeyID != "k2" || cfg.StorageGatewayPreviousSecret != strings.Repeat("p", 32) ||
		cfg.StorageGatewayPreviousKeyID != "k1" || !cfg.StorageGatewayPreviousUntil.Equal(until) || cfg.StorageGatewayLegacyURLs {
		t.Errorf("cfg = %+v", cfg)
	}
}

func TestLoad_StorageGatewayKeyRotationRefusals(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"previous secret without end": {"CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET": strings.Repeat("p", 32)},
		"end not RFC 3339": {"CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET": strings.Repeat("p", 32),
			"CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET_UNTIL": "tomorrow"},
		"short previous secret": {"CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET": "short",
			"CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET_UNTIL": "2026-12-15T12:00:00Z"},
		"end without previous secret":    {"CONQUEST_STORAGE_GATEWAY_PREVIOUS_SECRET_UNTIL": "2026-12-15T12:00:00Z"},
		"key ID without previous secret": {"CONQUEST_STORAGE_GATEWAY_PREVIOUS_KEY_ID": "k1"},
		"legacy not a bool":              {"CONQUEST_STORAGE_GATEWAY_LEGACY_URLS": "maybe"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CONQUEST_POSTGRES_DSN", "postgres://example")
			t.Setenv("CONQUEST_STORAGE_GATEWAY_SECRET", strings.Repeat("s", 32))
			for k, v := range env {
				t.Setenv(k, v)
			}
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CONQUEST_STORAGE_GATEWAY_") {
				t.Errorf("err = %v", err)
			}
		})
	}
}
